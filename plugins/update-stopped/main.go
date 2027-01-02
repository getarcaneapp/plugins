package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"getarcane.dev/types/v3/plugin"
)

type (
	settings struct {
		Exclude string `json:"exclude"`
		DryRun  bool   `json:"dryRun"`
	}

	runRecord struct {
		At      string   `json:"at"`
		Summary string   `json:"summary"`
		Updated []string `json:"updated"`
		Skipped []string `json:"skipped"`
		Errors  []string `json:"errors"`
	}
)

const (
	pluginID    = "update-stopped"
	runCooldown = 60 * time.Second
)

var (
	runMu      sync.Mutex
	stateMu    sync.RWMutex
	lastRun    time.Time
	lastRecord *runRecord
)

func main() {
	plugin.Register(plugin.Plugin{
		ID:      pluginID,
		Name:    "Update stopped",
		Version: "1.0.3",
		Author:  "OtterBoops",
		Description: "Update stopped containers (created or exited) without starting them whenever Arcane runs its updater.\n\n" +
			"Allow background access (`image-updates:apply`) so hooks fire on both scheduled auto-updates and manual updater runs.\n\n" +
			"Report issues at https://github.com/OtterBoops/arcane-update-stopped.",
		Permissions: []string{"image-updates:apply"},
		RBAC:        plugin.RBAC{Permissions: []string{"status", "save", "run"}},
		Commands: map[string]plugin.Handler{
			"status": showStatus,
			"save":   saveConfig,
			"run":    runManual,
		},
		Activities: map[string]string{
			"run": "Update stopped containers",
		},
		Hooks: plugin.Hooks{
			On: map[string]plugin.Handler{
				"action.after.run-updater": onUpdaterTrigger,
				"event.system.auto_update": onUpdaterTrigger,
			},
			Options: map[string]plugin.HookOptions{
				"action.after.run-updater": {TimeoutSeconds: 600},
				"event.system.auto_update": {TimeoutSeconds: 600},
			},
			UI: map[string]string{
				"sidebar": "Update stopped",
			},
		},
		Frontend: plugin.Frontend{
			Entry: "dist/index.html",
			Navigation: plugin.Navigation{
				Title: "Update stopped",
				Icon:  "refresh-cw",
			},
		},
	})
}

func showStatus(ctx plugin.Context) error {
	cfg := loadSettings(ctx)
	u, err := NewDockerUpdater()
	if err != nil {
		return err
	}
	defer func() { _ = u.Close() }()

	items, err := u.ListStopped(ctx, parseCSV(cfg.Exclude))
	if err != nil {
		return err
	}

	ctx.Result["settings"] = cfg
	ctx.Result["containers"] = items
	stateMu.RLock()
	if lastRecord != nil {
		ctx.Result["lastRun"] = *lastRecord
	}
	stateMu.RUnlock()
	return nil
}

func saveConfig(ctx plugin.Context) error {
	cfg := loadSettings(ctx)
	if v, ok := ctx.Params["exclude"].(string); ok {
		cfg.Exclude = strings.TrimSpace(v)
	}
	if v, ok := ctx.Params["dryRun"].(bool); ok {
		cfg.DryRun = v
	}
	if err := saveSettings(ctx, cfg); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	ctx.Result["settings"] = cfg
	return nil
}

func runManual(ctx plugin.Context) error {
	cfg := loadSettings(ctx)
	res, _, err := runWithCooldown(ctx, cfg, true, func(pct int, msg string) {
		_ = ctx.Progress(pct, msg)
	})
	if err != nil {
		return err
	}

	summary := res.Summary()
	if len(res.Updated) > 0 {
		summary += " | updated: " + strings.Join(res.Updated, ", ")
	}
	if len(res.Errors) > 0 {
		summary += " | errors: " + strings.Join(res.Errors, "; ")
	}
	_ = ctx.Progress(100, summary)

	ctx.Result["summary"] = res.Summary()
	ctx.Result["updated"] = res.Updated
	ctx.Result["skipped"] = res.Skipped
	ctx.Result["errors"] = res.Errors
	return nil
}

func onUpdaterTrigger(ctx plugin.Context) error {
	cfg := loadSettings(ctx)
	res, ran, err := runWithCooldown(ctx, cfg, false, nil)
	if err != nil {
		log.Printf("[%s] hook %s failed: %v", pluginID, ctx.Hook, err)
		return err
	}
	if !ran {
		return nil
	}
	log.Printf("[%s] hook %s complete: %s", pluginID, ctx.Hook, res.Summary())
	return nil
}

func runWithCooldown(ctx context.Context, cfg settings, force bool, onProgress func(int, string)) (Result, bool, error) {
	runMu.Lock()
	defer runMu.Unlock()

	if !force {
		stateMu.RLock()
		sinceLast := time.Since(lastRun)
		stateMu.RUnlock()
		if sinceLast < runCooldown {
			return Result{}, false, nil
		}
	}

	u, err := NewDockerUpdater()
	if err != nil {
		return Result{}, false, err
	}
	defer func() { _ = u.Close() }()

	opts := Options{
		Exclude:    parseCSV(cfg.Exclude),
		DryRun:     cfg.DryRun,
		OnProgress: onProgress,
	}
	res, err := u.UpdateStopped(ctx, opts)
	if err == nil {
		now := time.Now()
		stateMu.Lock()
		lastRun = now
		lastRecord = &runRecord{
			At:      now.UTC().Format(time.RFC3339),
			Summary: res.Summary(),
			Updated: res.Updated,
			Skipped: res.Skipped,
			Errors:  res.Errors,
		}
		stateMu.Unlock()
	}
	return res, true, err
}

func loadSettings(ctx plugin.Context) settings {
	var cfg settings
	applyRaw(&cfg, ctx.Config)
	if saved, err := ctx.Call(plugin.Request{
		Operation: "storage.get",
		Path:      map[string]string{"key": "settings"},
	}); err == nil {
		if m, ok := saved.(map[string]any); ok {
			applyRaw(&cfg, m)
		}
	}
	return cfg
}

func applyRaw(cfg *settings, m map[string]any) {
	if m == nil {
		return
	}
	if v, ok := m["exclude"].(string); ok {
		cfg.Exclude = v
	}
	// Back-compat with earlier snake_case key; canonical dryRun takes precedence below.
	switch v := m["dry_run"].(type) {
	case bool:
		cfg.DryRun = v
	case string:
		cfg.DryRun = parseBool(v)
	}
	switch v := m["dryRun"].(type) {
	case bool:
		cfg.DryRun = v
	case string:
		cfg.DryRun = parseBool(v)
	}
}

func saveSettings(ctx plugin.Context, cfg settings) error {
	_, err := ctx.Call(plugin.Request{
		Operation: "storage.set",
		Path:      map[string]string{"key": "settings"},
		Body: map[string]any{
			"exclude": cfg.Exclude,
			"dryRun":  cfg.DryRun,
		},
	})
	return err
}

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes":
		return true
	default:
		return false
	}
}

func parseCSV(s string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(s, ",") {
		if name := strings.TrimSpace(part); name != "" {
			out[name] = true
		}
	}
	return out
}
