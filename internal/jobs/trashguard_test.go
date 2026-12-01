package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/rclone/rclone/backend/local"

	"github.com/blaineam/enter-space-light/internal/settings"
)

func TestDeleteExcludedNeverReachesDeletedFiles(t *testing.T) {
	ctx := context.Background()
	dest := filepath.ToSlash(t.TempDir())
	job := settings.Job{Options: map[string]string{"delete_excluded": "true"}}
	if err := guardTrash(ctx, job, dest, nil); err != nil {
		t.Fatal("refused with nothing to lose:", err)
	}
	// A drive deeper inside the destination keeps its own.
	drive := dest + "/shared/drive"
	file := filepath.Join(filepath.FromSlash(drive), ".enterspace", "trash", "2031-01-01_abcdef", "a.txt")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		dest   string
		drives []string
		refuse bool
	}{
		{drive, nil, true},
		{dest, []string{drive}, true},
		{dest + "/elsewhere", []string{drive}, false},
		{dest + "/shared/dri", []string{drive}, false},
	} {
		err := guardTrash(ctx, job, c.dest, c.drives)
		if (err != nil) != c.refuse || c.refuse && !strings.Contains(err.Error(), "deleted files") {
			t.Errorf("%s with drives %v: %v", c.dest, c.drives, err)
		}
	}
	for _, harmless := range []map[string]string{nil, {"delete_excluded": "false"}} {
		if err := guardTrash(ctx, settings.Job{Options: harmless}, drive, nil); err != nil {
			t.Errorf("%v: %v", harmless, err)
		}
	}
	if !deletesExcluded(settings.Job{Options: map[string]string{"--delete-excluded": ""}}) {
		t.Error("the flag's other spelling slipped through")
	}
	if !within("nas:srv/a", "nas:") || !within("nas:srv/a", "nas:srv/") || within("nas:srvx", "nas:srv") {
		t.Error("within")
	}
}
