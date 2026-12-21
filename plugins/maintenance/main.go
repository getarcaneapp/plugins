package main

import "getarcane.dev/types/v3/plugin"

func main() {
	plugin.Register(plugin.Plugin{
		ID: "maintenance", Name: "Container maintenance", Version: "1.0.0",
		Description: "Inspect container state, restart a container and track recent stops.",
		Permissions: []string{"containers:list", "containers:read", "containers:restart"},
		Frontend:    plugin.Frontend{Entry: "frontend/index.html"},
		RBAC: plugin.RBAC{
			Permissions: []string{"restart", "history"},
			Roles:       []plugin.Role{{Name: "Operator", Permissions: []string{"restart", "history", "containers:restart"}}},
		},
		Commands: map[string]plugin.Handler{"restart": restart, "history": history},
		Hooks: plugin.Hooks{
			UI: map[string]string{
				"sidebar": "Maintenance", "dashboard.widget": "Container health",
				"container.tab": "Maintenance", "container.actions": "Review before restart",
			},
			BeforeContainerRestart: check,
			On: map[string]plugin.Handler{
				"lifecycle.start":               snapshot,
				"event.container.stop":          record("last-stop"),
				"event.container.die":           record("last-stop"),
				"action.after.container-action": record("last-action"),
			},
			Schedules: map[string]plugin.Handler{"*/15 * * * *": snapshot},
		},
	})
}

func check(ctx plugin.Context) error {
	path, _ := ctx.Params["path"].(map[string]any)
	protected, _ := ctx.Config["protectedContainer"].(string)
	if protected != "" && path["containerId"] == protected {
		return ctx.Deny("Restart is blocked during maintenance")
	}
	return nil
}

func restart(ctx plugin.Context) error {
	id, _ := ctx.Params["containerId"].(string)
	_, err := ctx.Call(plugin.Request{Operation: "container-action", Path: map[string]string{"containerId": id}, Query: map[string]string{"action": "restart"}})
	return err
}

func snapshot(ctx plugin.Context) error {
	counts, err := ctx.Call(plugin.Request{Operation: "container-status-counts"})
	if err != nil {
		return err
	}
	_, err = ctx.Call(plugin.Request{Operation: "storage.set", Path: map[string]string{"key": "snapshot"}, Body: counts})
	return err
}

func record(key string) plugin.Handler {
	return func(ctx plugin.Context) error {
		_, err := ctx.Call(plugin.Request{Operation: "storage.set", Path: map[string]string{"key": key}, Body: ctx.Params})
		return err
	}
}

func history(ctx plugin.Context) error {
	for name, key := range map[string]string{"lastAction": "last-action", "lastStop": "last-stop", "snapshot": "snapshot"} {
		data, err := ctx.Call(plugin.Request{Operation: "storage.get", Path: map[string]string{"key": key}})
		if err != nil {
			return err
		}
		ctx.Result[name] = data
	}
	return nil
}
