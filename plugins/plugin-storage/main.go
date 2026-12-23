package main

import (
	"context"
	"encoding/json/v2"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"getarcane.dev/types/v3/plugin"
	"getarcane.dev/types/v3/plugin/web"
)

type (
	usage struct {
		ID     string `json:"id"`
		Native int64  `json:"native"`
		Other  int64  `json:"other"`
		Assets int64  `json:"assets"`
	}

	report struct {
		Target   string  `json:"target"`
		Packages []usage `json:"packages"`
	}
)

func main() {
	routes := http.NewServeMux()
	routes.HandleFunc("GET /usage", serveUsage)
	plugin.Register(plugin.Plugin{
		ID:          "plugin-storage",
		Name:        "Plugin storage",
		Version:     "1.2.0",
		Author:      "Arcane",
		Description: "See how much disk space installed plugins use on each environment, broken down by platform.",
		Frontend:    plugin.Frontend{Entry: "dist/index.html", Navigation: plugin.Navigation{Icon: "hard-drive"}},
		Hooks:       plugin.Hooks{UI: map[string]string{"sidebar": "Plugin storage", "dashboard.widget": "Plugin storage"}},
		Commands:    map[string]plugin.Handler{"scan": scan},
		HTTP:        web.Serve(routes),
	})
}

func scan(ctx plugin.Context) error {
	found, err := measure(ctx)
	if err != nil {
		return err
	}
	ctx.Result["target"] = found.Target
	ctx.Result["packages"] = found.Packages
	return nil
}

func serveUsage(w http.ResponseWriter, r *http.Request) {
	found, err := measure(r.Context())
	if err != nil {
		log.Printf("scan plugin files: %v", err)
		http.Error(w, "could not scan plugin files", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, found); err != nil {
		log.Printf("write plugin usage: %v", err)
	}
}

func measure(ctx context.Context) (report, error) {
	// Arcane starts each plugin in its own data/plugins/<id> directory.
	dirs, err := os.ReadDir("..")
	if err != nil {
		return report{}, err
	}
	target := runtime.GOOS + "-" + runtime.GOARCH
	var packages []usage
	for _, dir := range dirs {
		if !dir.IsDir() || strings.HasPrefix(dir.Name(), ".") {
			continue
		}
		root := os.DirFS(filepath.Join("..", dir.Name()))
		if _, err := fs.Stat(root, "plugin.yaml"); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return report{}, err
		}
		item := usage{ID: dir.Name()}
		err := fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			switch {
			case path == "bin/"+target:
				item.Native = info.Size()
			case strings.HasPrefix(path, "bin/"):
				item.Other += info.Size()
			default:
				item.Assets += info.Size()
			}
			return nil
		})
		if err != nil {
			return report{}, err
		}
		packages = append(packages, item)
	}
	return report{Target: target, Packages: packages}, nil
}
