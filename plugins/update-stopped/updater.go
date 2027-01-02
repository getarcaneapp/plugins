package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	mobyContainer "github.com/moby/moby/api/types/container"
	mobyMount "github.com/moby/moby/api/types/mount"
	mobyNetwork "github.com/moby/moby/api/types/network"
	mobyClient "github.com/moby/moby/client"
)

type (
	// dockerAPI is the minimal Docker Engine surface used by Updater (keeps tests simple).
	dockerAPI interface {
		ContainerList(ctx context.Context, options mobyClient.ContainerListOptions) (mobyClient.ContainerListResult, error)
		ContainerInspect(ctx context.Context, containerID string, options mobyClient.ContainerInspectOptions) (mobyClient.ContainerInspectResult, error)
		ContainerRename(ctx context.Context, containerID string, options mobyClient.ContainerRenameOptions) (mobyClient.ContainerRenameResult, error)
		ContainerCreate(ctx context.Context, options mobyClient.ContainerCreateOptions) (mobyClient.ContainerCreateResult, error)
		ContainerRemove(ctx context.Context, containerID string, options mobyClient.ContainerRemoveOptions) (mobyClient.ContainerRemoveResult, error)
		NetworkConnect(ctx context.Context, networkID string, options mobyClient.NetworkConnectOptions) (mobyClient.NetworkConnectResult, error)
		ImagePull(ctx context.Context, refStr string, options mobyClient.ImagePullOptions) (mobyClient.ImagePullResponse, error)
		ImageInspect(ctx context.Context, imageID string, inspectOpts ...mobyClient.ImageInspectOption) (mobyClient.ImageInspectResult, error)
		Close() error
	}

	Options struct {
		Exclude    map[string]bool
		OnProgress func(percent int, message string)
		DryRun     bool
	}

	Result struct {
		Updated []string
		Skipped []string
		Errors  []string
	}

	Updater struct {
		cli dockerAPI
	}

	candidate struct {
		id      string
		name    string
		inspect mobyContainer.InspectResponse
		netDep  string // parent container ID or name if NetworkMode is "container:<ref>"
	}

	StoppedContainer struct {
		Name        string `json:"name"`
		Project     string `json:"project"`
		Image       string `json:"image"`
		ImageID     string `json:"imageId,omitempty"`
		State       string `json:"state"`
		Excluded    bool   `json:"excluded"`
		LabelOptOut bool   `json:"labelOptOut"`
	}
)

const (
	labelArcaneUpdater = "com.getarcaneapp.arcane.updater"
	labelComposeProj   = "com.docker.compose.project"
	labelComposeImage  = "com.docker.compose.image"
	backupSuffix       = "-update-stopped-old"
)

func (r Result) Summary() string {
	return fmt.Sprintf("%d updated, %d skipped, %d errors", len(r.Updated), len(r.Skipped), len(r.Errors))
}

func NewDockerUpdater() (*Updater, error) {
	cli, err := mobyClient.New(mobyClient.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("connect docker socket: %w", err)
	}
	return &Updater{cli: cli}, nil
}

func (u *Updater) Close() error {
	return u.cli.Close()
}

// ListStopped returns all stopped (created/exited) containers for the status UI without pulling images.
func (u *Updater) ListStopped(ctx context.Context, exclude map[string]bool) ([]StoppedContainer, error) {
	list, err := u.cli.ContainerList(ctx, mobyClient.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]StoppedContainer, 0)
	for _, c := range list.Items {
		name := cleanName(c.Names)
		if name == "" || (c.State != mobyContainer.StateExited && c.State != mobyContainer.StateCreated) || strings.HasSuffix(name, backupSuffix) {
			continue
		}
		imgRef := c.Image
		if isRawImageID(imgRef) {
			if info, inspectErr := u.cli.ContainerInspect(ctx, c.ID, mobyClient.ContainerInspectOptions{}); inspectErr == nil && info.Container.Config != nil && info.Container.Config.Image != "" {
				imgRef = info.Container.Config.Image
			}
		}
		proj := c.Labels[labelComposeProj]
		labelOff := strings.EqualFold(c.Labels[labelArcaneUpdater], "false")
		excluded := exclude[name] || (proj != "" && exclude[proj])
		out = append(out, StoppedContainer{
			Name:        name,
			Project:     proj,
			Image:       imgRef,
			ImageID:     c.ImageID,
			State:       string(c.State),
			Excluded:    excluded,
			LabelOptOut: labelOff,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (u *Updater) collectCandidates(ctx context.Context, exclude map[string]bool, res *Result) ([]candidate, error) {
	list, err := u.cli.ContainerList(ctx, mobyClient.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	var items []candidate
	for _, c := range list.Items {
		name := cleanName(c.Names)
		if name == "" || strings.HasSuffix(name, backupSuffix) || (c.State != mobyContainer.StateExited && c.State != mobyContainer.StateCreated) {
			continue
		}
		if shouldSkip(name, c.Labels, exclude) {
			res.Skipped = append(res.Skipped, name)
			continue
		}
		insp, inspectErr := u.cli.ContainerInspect(ctx, c.ID, mobyClient.ContainerInspectOptions{})
		if inspectErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: inspect: %v", name, inspectErr))
			continue
		}
		info := insp.Container
		if info.Config == nil || info.Config.Image == "" {
			res.Skipped = append(res.Skipped, name)
			continue
		}
		items = append(items, candidate{
			id:      c.ID,
			name:    name,
			inspect: info,
			netDep:  networkParentID(info.HostConfig),
		})
	}
	return items, nil
}

func recordReplaced(replaced map[string]string, item candidate, newID string) {
	replaced[item.id] = newID
	if sid := shortID(item.id); sid != "" && sid != item.id {
		replaced[sid] = newID
	}
	replaced[item.name] = newID
}

// UpdateStopped pulls newer images for stopped (created/exited) containers and recreates them without starting.
func (u *Updater) UpdateStopped(ctx context.Context, opts Options) (Result, error) {
	res := Result{
		Updated: []string{},
		Skipped: []string{},
		Errors:  []string{},
	}

	items, err := u.collectCandidates(ctx, opts.Exclude, &res)
	if err != nil {
		return res, err
	}

	ordered := orderByNetworkDep(items)
	// Map old container ID/name -> new container ID so network_mode: container:<ref> children follow recreated parents.
	replaced := make(map[string]string)

	type pullCacheEntry struct {
		err error
		id  string
	}
	pullCache := make(map[string]pullCacheEntry)
	pullCached := func(ref string) (string, error) {
		if cached, ok := pullCache[ref]; ok {
			return cached.id, cached.err
		}
		pulledID, pullErr := u.pullImage(ctx, ref)
		if ctx.Err() == nil {
			pullCache[ref] = pullCacheEntry{err: pullErr, id: pulledID}
		}
		return pulledID, pullErr
	}

	for i, item := range ordered {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return res, ctxErr
		}
		if opts.OnProgress != nil && len(ordered) > 0 {
			pct := (i * 95) / len(ordered)
			opts.OnProgress(pct, fmt.Sprintf("Checking %s (%d/%d)", item.name, i+1, len(ordered)))
		}
		newParentID, parentReplaced := replaced[item.netDep]
		ref := item.inspect.Config.Image

		pulledID, pullErr := pullCached(ref)
		if pullErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: pull %s: %v", item.name, ref, pullErr))
			if !parentReplaced {
				continue
			}
			// Parent was already recreated and removed; still rewire this child using its local image.
			pulledID = ""
		}

		imageChanged := pulledID != "" && pulledID != item.inspect.Image
		if !imageChanged && !parentReplaced {
			res.Skipped = append(res.Skipped, item.name)
			continue
		}

		// Re-check live state after the slow pull so we never clobber a container Sablier just woke up.
		freshRes, inspectErr := u.cli.ContainerInspect(ctx, item.id, mobyClient.ContainerInspectOptions{})
		if inspectErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: re-inspect: %v", item.name, inspectErr))
			continue
		}
		fresh := freshRes.Container
		if isContainerActive(fresh.State) {
			res.Skipped = append(res.Skipped, item.name+" (woke during pull)")
			continue
		}
		if fresh.Config == nil {
			res.Errors = append(res.Errors, item.name+": re-inspect: missing container config")
			continue
		}

		if opts.DryRun {
			recordReplaced(replaced, item, item.id)
			res.Updated = append(res.Updated, item.name+" (dry-run)")
			continue
		}

		newID, recreateErr := u.recreateStopped(ctx, item.name, fresh, pulledID, newParentID)
		if newID != "" {
			recordReplaced(replaced, item, newID)
		}
		if recreateErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", item.name, recreateErr))
			continue
		}
		res.Updated = append(res.Updated, item.name)
	}

	return res, nil
}

func (u *Updater) pullImage(ctx context.Context, ref string) (string, error) {
	// Skip local-only, digest-pinned, or raw image IDs that should not be pulled by tag.
	if strings.HasSuffix(ref, ":local") || strings.Contains(ref, "@sha256:") || isRawImageID(ref) {
		return "", nil
	}
	rc, err := u.cli.ImagePull(ctx, ref, mobyClient.ImagePullOptions{})
	if err != nil {
		return "", err
	}
	waitErr := rc.Wait(ctx)
	closeErr := rc.Close()
	if waitErr != nil {
		return "", waitErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	info, err := u.cli.ImageInspect(ctx, ref)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

func (u *Updater) recreateStopped(ctx context.Context, name string, old mobyContainer.InspectResponse, newImageID, newNetParentID string) (string, error) {
	if old.Config == nil {
		return "", errors.New("missing container config")
	}
	sid := shortID(old.ID)

	cfg := *old.Config
	if cfg.Hostname == sid {
		cfg.Hostname = ""
	}
	if old.Config.Labels != nil {
		cfg.Labels = maps.Clone(old.Config.Labels)
		if newImageID != "" {
			if _, hasComposeImg := cfg.Labels[labelComposeImage]; hasComposeImg {
				cfg.Labels[labelComposeImage] = newImageID
			}
		}
	}

	var hostCfg *mobyContainer.HostConfig
	if old.HostConfig != nil {
		hc := *old.HostConfig
		hc.Binds = preserveAnonymousVolumes(hc.Binds, hc.Mounts, old.Mounts)
		if newNetParentID != "" {
			hc.NetworkMode = mobyContainer.NetworkMode("container:" + newNetParentID)
		}
		hostCfg = &hc
	}

	endpoints := buildEndpointSettings(old.NetworkSettings, sid)
	if hostCfg != nil {
		if hostCfg.NetworkMode.IsContainer() || hostCfg.NetworkMode.IsHost() {
			cfg.Hostname = ""
			cfg.Domainname = ""
			endpoints = nil
		} else if hostCfg.NetworkMode.IsNone() {
			endpoints = nil
		}
	}

	// Pass at most one network to ContainerCreate (Docker API < 1.44 rejects >1),
	// matching HostConfig.NetworkMode when possible, then connect any extra networks after creation.
	var createNetCfg *mobyNetwork.NetworkingConfig
	var extraNets []string
	if len(endpoints) > 0 {
		netNames := slices.Sorted(maps.Keys(endpoints))
		primary := netNames[0]
		if hostCfg != nil {
			mode := string(hostCfg.NetworkMode)
			if _, hasMode := endpoints[mode]; hasMode {
				primary = mode
			} else if mode == "default" {
				if _, hasBridge := endpoints["bridge"]; hasBridge {
					primary = "bridge"
				}
			}
		}
		createNetCfg = &mobyNetwork.NetworkingConfig{
			EndpointsConfig: map[string]*mobyNetwork.EndpointSettings{
				primary: endpoints[primary],
			},
		}
		for _, netName := range netNames {
			if netName != primary {
				extraNets = append(extraNets, netName)
			}
		}
	}

	backupName := name + backupSuffix
	if _, err := u.cli.ContainerRename(ctx, old.ID, mobyClient.ContainerRenameOptions{NewName: backupName}); err != nil {
		return "", fmt.Errorf("rename old container: %w", err)
	}

	created, err := u.cli.ContainerCreate(ctx, mobyClient.ContainerCreateOptions{
		Config:           &cfg,
		HostConfig:       hostCfg,
		NetworkingConfig: createNetCfg,
		Name:             name,
	})
	if err != nil {
		// Roll back the rename with a detached context so cancellation does not strand the backup.
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_, _ = u.cli.ContainerRename(rollbackCtx, old.ID, mobyClient.ContainerRenameOptions{NewName: name})
		return "", fmt.Errorf("create container: %w", err)
	}

	for _, netName := range extraNets {
		_, connectErr := u.cli.NetworkConnect(ctx, netName, mobyClient.NetworkConnectOptions{
			Container:      created.ID,
			EndpointConfig: endpoints[netName],
		})
		if connectErr == nil {
			continue
		}
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_, _ = u.cli.ContainerRemove(rollbackCtx, created.ID, mobyClient.ContainerRemoveOptions{Force: true})
		_, _ = u.cli.ContainerRename(rollbackCtx, old.ID, mobyClient.ContainerRenameOptions{NewName: name})
		cancel()
		return "", fmt.Errorf("connect network %s: %w", netName, connectErr)
	}

	if _, removeErr := u.cli.ContainerRemove(ctx, old.ID, mobyClient.ContainerRemoveOptions{}); removeErr != nil {
		return created.ID, fmt.Errorf("created %s but failed to remove backup %s: %w", created.ID, backupName, removeErr)
	}
	return created.ID, nil
}

func preserveAnonymousVolumes(binds []string, hcMounts []mobyMount.Mount, active []mobyContainer.MountPoint) []string {
	out := slices.Clone(binds)
	seen := make(map[string]bool, len(out)+len(hcMounts))
	for _, b := range out {
		parts := strings.Split(b, ":")
		if len(parts) >= 2 && parts[1] != "" {
			seen[path.Clean(parts[1])] = true
		}
	}
	for _, m := range hcMounts {
		if m.Target != "" {
			seen[path.Clean(m.Target)] = true
		}
	}
	for _, m := range active {
		dest := path.Clean(m.Destination)
		if m.Type != mobyMount.TypeVolume || m.Name == "" || m.Destination == "" || seen[dest] {
			continue
		}
		spec := m.Name + ":" + m.Destination
		if !m.RW {
			spec += ":ro"
		}
		out = append(out, spec)
		seen[dest] = true
	}
	return out
}

func buildEndpointSettings(ns *mobyContainer.NetworkSettings, shortID string) map[string]*mobyNetwork.EndpointSettings {
	if ns == nil || len(ns.Networks) == 0 {
		return nil
	}
	endpoints := make(map[string]*mobyNetwork.EndpointSettings, len(ns.Networks))
	for netName, ep := range ns.Networks {
		if ep == nil {
			continue
		}
		clone := ep.Copy()
		// Clear runtime-assigned fields so Docker assigns cleanly on next start.
		clone.EndpointID = ""
		clone.Gateway = netip.Addr{}
		clone.IPAddress = netip.Addr{}
		clone.IPPrefixLen = 0
		clone.IPv6Gateway = netip.Addr{}
		clone.GlobalIPv6Address = netip.Addr{}
		clone.GlobalIPv6PrefixLen = 0
		clone.MacAddress = nil
		if len(clone.Aliases) > 0 {
			aliases := make([]string, 0, len(clone.Aliases))
			for _, a := range clone.Aliases {
				if a != shortID {
					aliases = append(aliases, a)
				}
			}
			clone.Aliases = aliases
		}
		endpoints[netName] = clone
	}
	return endpoints
}

func shouldSkip(name string, labels map[string]string, exclude map[string]bool) bool {
	if strings.HasSuffix(name, backupSuffix) {
		return true
	}
	if strings.EqualFold(labels[labelArcaneUpdater], "false") {
		return true
	}
	if exclude[name] {
		return true
	}
	if proj := labels[labelComposeProj]; proj != "" && exclude[proj] {
		return true
	}
	return false
}

func networkParentID(hc *mobyContainer.HostConfig) string {
	if hc == nil {
		return ""
	}
	mode := string(hc.NetworkMode)
	if id, ok := strings.CutPrefix(mode, "container:"); ok {
		return strings.TrimPrefix(id, "/")
	}
	return ""
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func isContainerActive(st *mobyContainer.State) bool {
	if st == nil {
		return false
	}
	if st.Running || st.Restarting || st.Paused {
		return true
	}
	return st.Status != "" && st.Status != mobyContainer.StateExited && st.Status != mobyContainer.StateCreated
}

// orderByNetworkDep puts network_mode parents before their children so children get the new parent ID.
func orderByNetworkDep(items []candidate) []candidate {
	byRef := make(map[string]candidate, len(items)*3)
	for _, it := range items {
		byRef[it.id] = it
		if sid := shortID(it.id); sid != "" && sid != it.id {
			byRef[sid] = it
		}
		if it.name != "" {
			byRef[it.name] = it
		}
	}
	// Deterministic base order by name.
	sorted := make([]candidate, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })

	visited := make(map[string]bool, len(items))
	out := make([]candidate, 0, len(items))
	var visit func(c candidate)
	visit = func(c candidate) {
		if visited[c.id] {
			return
		}
		visited[c.id] = true
		if c.netDep != "" {
			if parent, ok := byRef[c.netDep]; ok {
				visit(parent)
			}
		}
		out = append(out, c)
	}
	for _, it := range sorted {
		visit(it)
	}
	return out
}

func cleanName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}

func isRawImageID(ref string) bool {
	if strings.HasPrefix(ref, "sha256:") {
		return true
	}
	// 12+ hex chars with no ":" or "/" (like "7743465f7013").
	if len(ref) >= 12 && !strings.ContainsAny(ref, ":/") {
		for _, r := range ref {
			if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
				return false
			}
		}
		return true
	}
	return false
}
