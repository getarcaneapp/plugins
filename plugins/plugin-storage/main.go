package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"getarcane.dev/types/v3/plugin"
)

type usage struct {
	ID     string `json:"id"`
	Native int64  `json:"native"`
	Other  int64  `json:"other"`
	Assets int64  `json:"assets"`
}

func main() {
	plugin.Register(plugin.Plugin{
		ID:          "plugin-storage",
		Name:        "Plugin storage",
		Version:     "1.0.1",
		Author:      "Arcane",
		Description: "See how much disk space installed plugins use on each environment, broken down by platform.",
		Frontend:    plugin.Frontend{Entry: "dist/index.html", Navigation: plugin.Navigation{Icon: "hard-drive"}},
		Hooks:       plugin.Hooks{UI: map[string]string{"sidebar": "Plugin storage", "dashboard.widget": "Plugin storage"}},
		Commands:    map[string]plugin.Handler{"scan": scan},
	})
}

func scan(ctx plugin.Context) error {
	// Arcane starts each plugin in its own data/plugins/<id> directory.
	dirs, err := os.ReadDir("..")
	if err != nil {
		return err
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
			return err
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
			return err
		}
		packages = append(packages, item)
	}
	ctx.Result["target"] = target
	ctx.Result["packages"] = packages
	return nil
}
