// Package packs holds the logic behind the paid libraries and tools (Doppel,
// Space Inspector, Photos, Music, Theater). Everything works through rclone's
// rc calls, so it runs over any storage the free core can reach, and tests fake
// the Caller.
package packs

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/blaineam/enter-space-light/internal/rcl"
)

// Entry is one listed file or folder.
type Entry struct {
	Path    string            `json:"Path"`
	Name    string            `json:"Name"`
	Size    int64             `json:"Size"`
	ModTime time.Time         `json:"ModTime"`
	IsDir   bool              `json:"IsDir"`
	Hashes  map[string]string `json:"Hashes,omitempty"`
}

// ListDir lists one folder (not recursive). Hashes come along only when the
// backend has them natively; nothing is downloaded.
func ListDir(ctx context.Context, c rcl.Caller, fsName, dir string, hashes bool) ([]Entry, error) {
	opt := rcl.Params{"noMimeType": true}
	if hashes {
		opt["showHash"] = true
	}
	out, err := c.Call(ctx, "operations/list", rcl.Params{"fs": fsName, "remote": dir, "opt": opt})
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(out["list"])
	var items []Entry
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("unreadable listing: %w", err)
	}
	return items, nil
}

// Walk visits every folder under root, parents before children. visit gets the
// folder's own path and its direct entries. A folder that cannot be read is
// reported through onErr (and skipped) so one bad folder never ends a scan;
// a nil onErr ignores it. Returning an error from visit stops the walk.
func Walk(ctx context.Context, c rcl.Caller, fsName, root string, hashes bool, visit func(dir string, entries []Entry) error, onErr func(dir string, err error)) error {
	stack := []string{strings.Trim(root, "/")}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		items, err := ListDir(ctx, c, fsName, dir, hashes)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if onErr != nil {
				onErr(dir, err)
			}
			continue
		}
		for i := range items {
			if items[i].Path == "" {
				items[i].Path = path.Join(dir, items[i].Name)
			}
		}
		if err := visit(dir, items); err != nil {
			return err
		}
		subs := []string{}
		for _, e := range items {
			if e.IsDir {
				subs = append(subs, e.Path)
			}
		}
		// Reverse-sorted so the stack pops them alphabetically.
		sort.Sort(sort.Reverse(sort.StringSlice(subs)))
		stack = append(stack, subs...)
	}
	return nil
}

// Within reports whether p is root or lies under it (both slash paths, no
// leading slash). It is how deletes are kept inside the folder that was scanned.
func Within(root, p string) bool {
	root, p = strings.Trim(root, "/"), strings.Trim(p, "/")
	if strings.Contains("/"+p+"/", "/../") || strings.Contains("/"+p+"/", "/./") {
		return false
	}
	return root == "" || p == root || strings.HasPrefix(p, root+"/")
}

// Delete removes one file or folder through rclone. Backends with a trash
// (Drive, OneDrive…) keep it there; the others delete for good.
func Delete(ctx context.Context, c rcl.Caller, fsName, p string, isDir bool) error {
	method := "operations/deletefile"
	if isDir {
		method = "operations/purge"
	}
	_, err := c.Call(ctx, method, rcl.Params{"fs": fsName, "remote": p})
	return err
}
