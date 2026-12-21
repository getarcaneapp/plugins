package main

import (
	"bufio"
	"cmp"
	"os"
	"strings"
	"sync"
	"time"

	"getarcane.dev/types/v3/plugin"
)

type index struct {
	lines []string
	mu    sync.RWMutex
}

func main() {
	logs := &index{}
	plugin.Register(plugin.Plugin{
		ID: "log-index", Name: "Live log index", Version: "1.0.0",
		Description: "Search the last 2,000 lines from a log file mounted on this environment. Set config.path to the file to watch.",
		Run:         logs.watch,
		Commands:    map[string]plugin.Handler{"search": logs.search},
		RBAC:        plugin.RBAC{Permissions: []string{"search"}},
		Hooks:       plugin.Hooks{UI: map[string]string{"sidebar": "Live log index"}},
		Frontend: plugin.Frontend{Form: &plugin.Form{
			Method: "search", Submit: "Search",
			Fields:  []plugin.Field{{Key: "text", Type: "text", Label: "Contains"}},
			Results: map[string]string{"count": "Matching lines", "last": "Latest match"},
		}},
	})
}

func (l *index) watch(ctx plugin.Context) error {
	path, _ := ctx.Config["path"].(string)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var offset int64
	var last os.FileInfo
	for {
		file, err := os.Open(cmp.Or(path, "app.log"))
		if err == nil {
			info, statErr := file.Stat()
			if statErr == nil && info.Mode().IsRegular() {
				if last == nil || !os.SameFile(info, last) || info.Size() < offset {
					offset = 0
				}
				last = info
				if _, err = file.Seek(offset, 0); err == nil {
					reader := bufio.NewReader(file)
					for ctx.Err() == nil {
						line, readErr := reader.ReadString('\n')
						if readErr != nil {
							break
						}
						offset += int64(len(line))
						l.mu.Lock()
						l.lines = append(l.lines, strings.TrimSpace(line))
						if len(l.lines) > 2000 {
							l.lines = l.lines[1:]
						}
						l.mu.Unlock()
					}
				}
			}
			_ = file.Close()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (l *index) search(ctx plugin.Context) error {
	text, _ := ctx.Params["text"].(string)
	count := 0
	last := ""
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			count++
			last = line
		}
	}
	ctx.Result["count"] = count
	ctx.Result["last"] = last
	return nil
}
