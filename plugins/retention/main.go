package main

import (
	"cmp"
	"errors"

	"getarcane.dev/types/v3/plugin"
)

func main() {
	plugin.Register(plugin.Plugin{
		ID:          "retention",
		Name:        "Backup storage calculator",
		Version:     "1.0.0",
		Description: "Estimate storage for a set of full backups.",
		Frontend: plugin.Frontend{
			Navigation: plugin.Navigation{Title: "Backup storage calculator", Icon: "hard-drive"},
			Form: &plugin.Form{
				Method: "estimate", Submit: "Calculate",
				Fields:  []plugin.Field{{Key: "size", Label: "Size per backup (GiB)", Type: "number", Min: new(0.0)}},
				Results: map[string]string{"copies": "Backups", "total": "Total storage (GiB)"},
			},
		},
		Commands: map[string]plugin.Handler{"estimate": estimate},
	})
}

func estimate(ctx plugin.Context) error {
	size, ok := ctx.Params["size"].(float64)
	copies, _ := ctx.Config["copies"].(float64)
	if !ok || size < 0 || copies < 0 || copies != float64(int(copies)) {
		return errors.New("invalid backup size or copy count")
	}
	count := cmp.Or(int(copies), 7)
	ctx.Result["copies"] = count
	ctx.Result["total"] = size * float64(count)
	return nil
}
