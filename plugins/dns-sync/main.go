package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/miekg/dns"

	"getarcane.dev/types/v3/plugin"
	"getarcane.dev/types/v3/plugin/web"
)

const (
	synced    = "synced"
	pending   = "pending"
	exists    = "exists"
	refused   = "refused"
	failed    = "failed"
	duplicate = "duplicate"
	invalid   = "invalid"
	noAddress = "no-ip"

	otherMachine = "Published by another machine"
	fullCheck    = 15 * time.Minute
)

type (
	settings struct {
		Server    string `json:"server"`
		Zone      string `json:"zone"`
		Key       string `json:"key"`
		Secret    string `json:"secret"`
		Algorithm string `json:"algorithm"`
		Owner     string `json:"owner"`
		// Network limits the published IPs to one Docker network.
		Network string `json:"network"`
		// Addresses replace the IPs of the containers.
		Addresses []netip.Addr `json:"addresses"`
		// Disabled withdraws all names of this machine.
		Disabled bool `json:"disabled"`
	}

	container struct {
		Names           []string `json:"names"`
		NetworkSettings struct {
			Networks map[string]struct {
				IPv4 netip.Addr `json:"ipAddress"`
				IPv6 netip.Addr `json:"globalIPv6Address"`
			} `json:"networks"`
		} `json:"networkSettings"`
	}

	record struct {
		Name      string       `json:"name"`
		Container string       `json:"container"`
		State     string       `json:"state"`
		Detail    string       `json:"detail"`
		Addresses []netip.Addr `json:"addresses"`
	}

	status struct {
		Synced  time.Time `json:"synced"`
		Server  string    `json:"server"`
		Zone    string    `json:"zone"`
		Problem string    `json:"problem"`
		Records []record  `json:"records"`
		cfg     settings
		checked time.Time
	}
)

var (
	last     atomic.Pointer[status]
	requests = make(chan chan struct{})
	// RFC 1123 host names are stricter than container names.
	validLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	toLabel    = strings.NewReplacer("_", "-", ".", "-")
)

func main() {
	plugin.Register(plugin.Plugin{
		ID:      "dns-sync",
		Name:    "DNS sync",
		Version: "1.2.1",
		Author:  "Arcane",
		Description: "Publish running containers in your DNS zone and remove them when they stop. " +
			"Uses RFC 2136 updates with a TSIG key, and marks its records with DHCID (RFC 4701). Existing names are never changed.\n\n" +
			"Allow background access, then set the server, zone and key on the plugin's page. " +
			"The key must be allowed to update A, AAAA and DHCID records.\n\n" +
			"To keep records after a reinstall, set a unique `owner` under `plugins.dns-sync.config` in each machine's `plugins.yaml`.",
		Permissions: []string{"containers:list"},
		RBAC:        plugin.RBAC{Permissions: []string{"status", "save", "secret"}},
		Frontend:    plugin.Frontend{Entry: "dist/index.html"},
		Commands:    map[string]plugin.Handler{"status": showStatus, "sync": syncNow, "save": save, "networks": listNetworks, "secret": readSecret},
		Run:         run,
		Hooks:       plugin.Hooks{UI: map[string]string{"sidebar": "DNS sync"}},
	})
}

// run is the only place that syncs. A command has the caller's permissions, could miss containers and withdraw their names.
func run(ctx plugin.Context) error {
	next := time.NewTimer(5 * time.Second) // Arcane registers the plugin after starting it.
	defer next.Stop()
	for {
		var done chan struct{}
		select {
		case <-ctx.Done():
			return nil
		case <-next.C:
		case done = <-requests:
		}
		limited, cancel := context.WithTimeout(ctx, 50*time.Second)
		sync(ctx.WithContext(limited), done != nil)
		cancel()
		if done != nil {
			close(done)
		}
		next.Reset(time.Minute)
	}
}

// syncNow asks the worker for a sync and waits until it is done.
func syncNow(ctx plugin.Context) error {
	done := make(chan struct{})
	select {
	case requests <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func showStatus(ctx plugin.Context) error {
	raw, err := rawSettings(ctx)
	if err != nil {
		return err
	}
	if cfg, parseErr := parseSettings(raw); parseErr == nil {
		// Never send the secret back.
		ctx.Result["settings"] = settings{
			Server:    cfg.Server,
			Zone:      cfg.Zone,
			Key:       cfg.Key,
			Algorithm: cfg.Algorithm,
			Network:   cfg.Network,
			Addresses: cfg.Addresses,
			Disabled:  cfg.Disabled,
		}
	}
	if current := last.Load(); current != nil {
		ctx.Result["sync"] = current
	}
	return nil
}

// save stores settings that take priority over plugins.yaml. An empty secret keeps the current one.
func save(ctx plugin.Context) error {
	merged, err := rawSettings(ctx)
	if err != nil {
		return err
	}
	changes := maps.Collect(maps.All(ctx.Params))
	if changes["secret"] == "" {
		changes["secret"] = merged["secret"]
	}
	maps.Copy(merged, changes)
	if _, parseErr := parseSettings(merged); parseErr != nil {
		return parseErr
	}
	_, err = ctx.Call(plugin.Request{
		Operation: "storage.set",
		Path:      map[string]string{"key": "settings"},
		Body:      changes,
	})
	return err
}

// readSecret lets the page copy the secret to environments that have none. It needs its own permission.
func readSecret(ctx plugin.Context) error {
	raw, err := rawSettings(ctx)
	if err != nil {
		return err
	}
	ctx.Result["secret"] = raw["secret"]
	return nil
}

// listNetworks returns the networks of the running containers, for the choice in the settings.
func listNetworks(ctx plugin.Context) error {
	containers, err := running(ctx)
	if err != nil {
		return err
	}
	names := make(map[string]bool)
	for _, c := range containers {
		for name := range c.NetworkSettings.Networks {
			names[name] = true
		}
	}
	ctx.Result["networks"] = slices.Sorted(maps.Keys(names))
	return nil
}

func rawSettings(ctx plugin.Context) (map[string]any, error) {
	value, err := ctx.Call(plugin.Request{
		Operation: "storage.get",
		Path:      map[string]string{"key": "settings"},
	})
	if err != nil {
		return nil, err
	}
	raw := maps.Collect(maps.All(ctx.Config))
	if saved, ok := value.(map[string]any); ok {
		maps.Copy(raw, saved)
	}
	return raw, nil
}

func sync(ctx plugin.Context, full bool) {
	raw, err := rawSettings(ctx)
	if err == nil && len(raw) == 0 {
		return
	}
	var cfg settings
	var records []record
	var problem string
	if err == nil {
		cfg, err = parseSettings(raw)
	}
	checked := time.Now()
	var settled map[string]record
	if previous := last.Load(); !full && previous != nil && time.Since(previous.checked) < fullCheck && reflect.DeepEqual(previous.cfg, cfg) {
		checked, settled = previous.checked, previous.settled()
	}
	if err == nil {
		records, err = reconcile(ctx, cfg, settled)
	}
	if err != nil {
		problem = err.Error()
	}
	current := &status{
		Synced:  time.Now(),
		Server:  cfg.Server,
		Zone:    cfg.Zone,
		Problem: problem,
		Records: records,
		cfg:     cfg,
		checked: checked,
	}
	// Repeating the same problems every minute would flood the log.
	if previous := last.Swap(current); current.issues() != "" && (previous == nil || previous.issues() != current.issues()) {
		log.Print(current.issues())
	}
}

func (s *status) issues() string {
	var issues []string
	if s.Problem != "" {
		issues = append(issues, s.Problem)
	}
	for _, item := range s.Records {
		if slices.Contains([]string{refused, failed, duplicate, invalid}, item.State) {
			issues = append(issues, item.Name+": "+cmp.Or(item.Detail, item.State))
		}
	}
	return strings.Join(issues, "; ")
}

func (s *status) settled() map[string]record {
	records := make(map[string]record, len(s.Records))
	for _, item := range s.Records {
		if item.State == synced || (item.State == exists && item.Detail != otherMachine) {
			records[item.Name] = item
		}
	}
	return records
}

func reconcile(ctx plugin.Context, cfg settings, settled map[string]record) ([]record, error) {
	var containers []container
	var err error
	if !cfg.Disabled {
		containers, err = running(ctx)
	}
	if err != nil {
		return nil, err
	}
	records, rejected := desired(cfg, containers)
	for name, item := range records {
		if old, ok := settled[name]; ok && slices.Equal(old.Addresses, item.Addresses) {
			records[name] = record{
				Name:      name,
				Container: item.Container,
				State:     old.State,
				Addresses: item.Addresses,
			}
		}
	}
	err = update(ctx, cfg, records)
	return slices.SortedFunc(slices.Values(slices.AppendSeq(rejected, maps.Values(records))), func(a, b record) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Container, b.Container))
	}), err
}

// update publishes the records and replaces each one with its result.
func update(ctx plugin.Context, cfg settings, records map[string]record) error {
	id, err := identity(ctx, cfg.Owner)
	if err != nil {
		return err
	}
	saved, err := loadNames(ctx)
	if err != nil {
		return err
	}
	names := slices.Compact(slices.Sorted(slices.Values(slices.AppendSeq(slices.Clone(saved), maps.Keys(records)))))
	// Save new names first. A crash after publishing would otherwise leave records nobody removes.
	if saveErr := saveNames(ctx, saved, names); saveErr != nil {
		return saveErr
	}
	due := func(name string) bool {
		item, want := records[name]
		return !want || item.State == pending
	}
	if !slices.ContainsFunc(names, due) {
		return nil
	}
	server, err := dial(ctx, cfg, id)
	if err != nil {
		return err
	}
	defer func() { _ = server.conn.Close() }()

	kept := make([]string, 0, len(names))
	for _, name := range names {
		if !due(name) {
			kept = append(kept, name)
			continue
		}
		item, want := records[name]
		if want {
			err = server.publish(ctx, name, item.Addresses)
		} else {
			err = server.withdraw(ctx, name)
		}
		moved := !dns.IsSubDomain(cfg.Zone, name) // Published before the zone setting changed.
		result, known := errors.AsType[rejection](err)
		switch {
		case err == nil:
			result = rejection{State: synced}
		case moved && errors.Is(err, errNotAuth):
			result = rejection{State: failed, Detail: "NOTAUTH"}
		case !known:
			return fmt.Errorf("update %s: %w", name, err)
		}
		if want || err != nil {
			records[name] = record{
				Name:      name,
				Container: item.Container,
				State:     result.State,
				Detail:    result.Detail,
				Addresses: item.Addresses,
			}
		}
		// Retry a refused removal, unless its zone is no longer ours to update.
		if want || (err != nil && !moved) {
			kept = append(kept, name)
		}
	}
	return saveNames(ctx, names, kept)
}

// identity returns this machine's DUID-UUID (RFC 6355), which DHCID records are derived from.
func identity(ctx plugin.Context, owner string) (uuid.UUID, error) {
	if owner != "" {
		sum := sha256.Sum256([]byte("dns-sync:" + owner))
		sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80 // Version 8 for custom UUIDs, RFC 9562.
		return uuid.UUID(sum[:16]), nil
	}
	path := map[string]string{"key": "duid"}
	value, err := ctx.Call(plugin.Request{Operation: "storage.get", Path: path})
	if err != nil {
		return uuid.UUID{}, err
	}
	if saved, ok := value.(string); ok {
		return uuid.Parse(saved)
	}
	id := uuid.New()
	_, err = ctx.Call(plugin.Request{
		Operation: "storage.set",
		Path:      path,
		Body:      id.String(),
	})
	return id, err
}

func parseSettings(raw map[string]any) (settings, error) {
	data, err := json.Marshal(raw)
	if err != nil {
		return settings{}, err
	}
	var cfg settings
	if parseErr := json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)); parseErr != nil {
		if bad, ok := errors.AsType[*json.SemanticError](parseErr); ok {
			return settings{}, fmt.Errorf("invalid setting %s", strings.Trim(string(bad.JSONPointer), "/"))
		}
		return settings{}, parseErr
	}
	if cfg.Server == "" || cfg.Zone == "" || cfg.Key == "" || cfg.Secret == "" {
		return settings{}, errors.New("set server, zone, key and secret")
	}
	if _, ok := dns.IsDomainName(cfg.Zone); !ok {
		return settings{}, fmt.Errorf("invalid zone %q", cfg.Zone)
	}
	if _, decodeErr := base64.StdEncoding.DecodeString(cfg.Secret); decodeErr != nil {
		return settings{}, errors.New("invalid secret")
	}
	server := cfg.Server
	if _, _, splitErr := net.SplitHostPort(server); splitErr != nil {
		server = net.JoinHostPort(strings.Trim(server, "[]"), "53")
	}
	return settings{
		Server:    server,
		Zone:      dns.CanonicalName(cfg.Zone),
		Key:       dns.CanonicalName(cfg.Key),
		Secret:    cfg.Secret,
		Algorithm: dns.CanonicalName(cmp.Or(cfg.Algorithm, "hmac-sha256")),
		Owner:     cfg.Owner,
		Network:   cfg.Network,
		Addresses: cfg.Addresses,
		Disabled:  cfg.Disabled,
	}, nil
}

func running(ctx plugin.Context) ([]container, error) {
	resp, err := web.Open(ctx, plugin.Request{
		Operation: "list-containers",
		Query:     map[string]string{"status": "running", "limit": "-1"},
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusForbidden && ctx.Invocation() == 0 {
		return nil, errors.New("allow background access with containers:list")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list containers: %s", resp.Status)
	}
	var list struct {
		Data []container `json:"data"`
	}
	if err := json.UnmarshalRead(resp.Body, &list); err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	return list.Data, nil
}

// desired returns the records to publish by host name, and those that cannot be published.
func desired(cfg settings, containers []container) (map[string]record, []record) {
	sources := make(map[string][]netip.Addr, len(containers))
	for _, c := range containers {
		addrs := slices.Clone(cfg.Addresses)
		if len(addrs) == 0 {
			for name, network := range c.NetworkSettings.Networks {
				if cfg.Network == "" || cfg.Network == name {
					addrs = append(addrs, network.IPv4, network.IPv6)
				}
			}
		}
		addrs = slices.DeleteFunc(addrs, func(addr netip.Addr) bool { return !addr.IsValid() })
		slices.SortFunc(addrs, netip.Addr.Compare)
		for _, name := range c.Names {
			// Docker lists legacy links as "other-container/alias".
			if !strings.Contains(name, "/") {
				sources[name] = slices.Compact(addrs)
			}
		}
	}
	records := make(map[string]record, len(sources))
	var rejected []record
	for _, source := range slices.Sorted(maps.Keys(sources)) {
		label := strings.Trim(toLabel.Replace(strings.ToLower(source)), "-")
		name := label + "." + cfg.Zone
		_, fits := dns.IsDomainName(name)
		_, taken := records[name]
		state := pending
		switch {
		case !validLabel.MatchString(label) || !fits:
			name, state = source, invalid
		case len(sources[source]) == 0:
			state = noAddress
		case taken:
			state = duplicate
		}
		item := record{
			Name:      name,
			Container: source,
			State:     state,
			Addresses: sources[source],
		}
		if state == pending {
			records[name] = item
		} else {
			rejected = append(rejected, item)
		}
	}
	return records, rejected
}

func loadNames(ctx plugin.Context) ([]string, error) {
	value, err := ctx.Call(plugin.Request{
		Operation: "storage.get",
		Path:      map[string]string{"key": "names"},
	})
	if err != nil {
		return nil, err
	}
	stored, _ := value.([]any)
	names := make([]string, 0, len(stored))
	for _, item := range stored {
		if name, ok := item.(string); ok {
			names = append(names, name)
		}
	}
	return names, nil
}

func saveNames(ctx plugin.Context, previous, names []string) error {
	if slices.Equal(previous, names) {
		return nil
	}
	_, err := ctx.Call(plugin.Request{
		Operation: "storage.set",
		Path:      map[string]string{"key": "names"},
		Body:      names,
	})
	return err
}
