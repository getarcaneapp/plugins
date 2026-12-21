package main

import (
	"time"

	"getarcane.dev/types/v3/plugin"
)

func main() {
	plugin.Register(plugin.Plugin{
		Name:        "Business Hours",
		Version:     "1.0.0",
		Description: "Block container restarts on weekdays from 09:00 to 17:00 UTC.",
		Hooks: plugin.Hooks{
			BeforeContainerRestart: func(ctx plugin.Context) error {
				now := time.Now().UTC()
				if now.Weekday() >= time.Monday && now.Weekday() <= time.Friday && now.Hour() >= 9 && now.Hour() < 17 {
					return ctx.Deny("Restarts are blocked during business hours")
				}
				return nil
			},
		},
	})
}
