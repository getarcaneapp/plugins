package main

import "getarcane.dev/types/v3/plugin"

func main() {
	plugin.Register(plugin.Plugin{
		ID: "rolling-restart", Name: "Rolling restart", Version: "1.0.0", Author: "Arcane",
		Description: "Select running containers and restart them one at a time. The queue stops on the first error.",
		Permissions: []string{"containers:list", "containers:restart"},
		Frontend:    plugin.Frontend{Entry: "index.html"},
		Hooks:       plugin.Hooks{UI: map[string]string{"sidebar": "Rolling restart"}},
	})
}
