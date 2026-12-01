package engine_test

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/rclone/rclone/backend/memory"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/object"

	"github.com/blaineam/enter-space-light/internal/cloudfiles/engine"
)

func keeping(c *engine.Config) { c.KeepDeleted = true }

var batchName = regexp.MustCompile(`\.enterspace/trash/(\d{4}-\d{2}-\d{2})_[0-9A-Za-z]{6}(~\d+)?/`)

// split divides what the server holds into ordinary files and deleted ones,
// the latter as "path = content", sorted.
func (r *rig) split() (live map[string]string, gone []string) {
	live = map[string]string{}
	for p, content := range r.server() {
		if loc := batchName.FindStringIndex(p); loc != nil {
			gone = append(gone, p[:loc[0]]+p[loc[1]:]+" = "+content)
		} else {
			live[p] = content
		}
	}
	sort.Strings(gone)
	return live, gone
}

func (r *rig) wantSplit(live map[string]string, gone ...string) {
	r.t.Helper()
	l, g := r.split()
	sort.Strings(gone)
	if len(l) != len(live) {
		r.t.Fatalf("live files %v, want %v", l, live)
	}
	for k, v := range live {
		if l[k] != v {
			r.t.Fatalf("live files %v, want %v", l, live)
		}
	}
	if strings.Join(g, "\n") != strings.Join(gone, "\n") {
		r.t.Fatalf("deleted files %q, want %q", g, gone)
	}
}

// remove is a delete that Windows carries out.
func (r *rig) remove(rel string, dir bool) {
	r.t.Helper()
	r.ask(rel, dir)
	delete(r.local.nodes, rel)
	r.commit()
}

func (r *rig) deletedFiles() []engine.Deleted {
	r.t.Helper()
	files, total, _, err := r.e.DeletedFiles(ctx)
	if err != nil || total != len(files) {
		r.t.Fatalf("DeletedFiles: %d of %d, %v", len(files), total, err)
	}
	return files
}

func TestADeletedFileIsKeptOnTheServer(t *testing.T) {
	r := newRig(t, keeping)
	r.put("d/a.txt", "a")
	r.put("keep.txt", "k")
	r.open("")
	r.open("d")
	r.remove("d/a.txt", false) // never downloaded
	r.wantSplit(map[string]string{"keep.txt": "k"}, "d/a.txt = a")
	got := r.deletedFiles()
	if len(got) != 1 || got[0].Path != "d/a.txt" || got[0].Day != "2031-05-04" || got[0].Size != 1 {
		t.Fatalf("listed %+v", got)
	}
	// The folder it came from can still be deleted, and nothing shows.
	r.remove("d", true)
	r.pull()
	if _, shown := r.local.nodes[".enterspace"]; shown {
		t.Fatal("the drive shows the trash")
	}
	r.wantSplit(map[string]string{"keep.txt": "k"}, "d/a.txt = a")
}

func TestAskingToDeleteMovesNothing(t *testing.T) {
	r := newRig(t, keeping)
	r.put("a.txt", "a")
	r.open("")
	r.ask("a.txt", false)
	r.commit()
	r.e.Undelete("a.txt")
	r.commit()
	r.wantSplit(map[string]string{"a.txt": "a"})
}

func TestTwoDeletesOfOneNameBothSurvive(t *testing.T) {
	r := newRig(t, keeping)
	for _, content := range []string{"first", "second", "third"} {
		r.put("a.txt", content)
		r.pull()
		if _, ok := r.local.nodes["a.txt"]; !ok {
			r.open("")
		}
		r.remove("a.txt", false)
	}
	r.wantSplit(map[string]string{}, "a.txt = first", "a.txt = second", "a.txt = third")
}

func TestWithoutKeepingADeleteIsFinal(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "a")
	r.open("")
	r.remove("a.txt", false)
	r.wantSplit(map[string]string{})
}

// broken is a server whose moves fail.
type broken struct {
	fs.Fs
	features *fs.Features
}

func (b *broken) Features() *fs.Features { return b.features }

func TestAFileThatCantBeMovedAsideIsNotDeleted(t *testing.T) {
	now := time.Date(2031, 5, 4, 13, 7, 0, 0, time.UTC)
	r := newRig(t, keeping, func(c *engine.Config) {
		ft := *c.Fs.Features()
		ft.Move = func(context.Context, fs.Object, string) (fs.Object, error) { return nil, errors.New("no room") }
		ft.Copy = nil
		c.Fs = &broken{Fs: c.Fs, features: &ft}
		c.Now = func() time.Time { return now }
	})
	r.put("a.txt", "precious")
	r.open("")
	r.ask("a.txt", false)
	delete(r.local.nodes, "a.txt")
	if refused := r.e.CommitDeletes(ctx, 0); len(refused) > 0 {
		t.Fatalf("given up at once: %v", refused)
	}
	r.wantSplit(map[string]string{"a.txt": "precious"})
	now = now.Add(11 * time.Minute)
	refused := r.e.CommitDeletes(ctx, 0)
	if err := refused["a.txt"]; err == nil || !strings.Contains(err.Error(), "Deleted files") {
		t.Fatalf("refused: %v", refused)
	}
	r.wantSplit(map[string]string{"a.txt": "precious"})
	r.pull() // and it comes back
	if _, ok := r.local.nodes["a.txt"]; !ok {
		t.Fatal("the file didn't reappear")
	}
}

// Buckets can't move, only copy and delete, and each keeps its own trash.
func TestADriveOfBucketsKeepsEachBucketsDeletedFiles(t *testing.T) {
	mem, err := fs.NewFs(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if !engine.CanKeepDeleted(mem) || !mem.Features().BucketBased {
		t.Fatalf("the memory backend changed: %+v", mem.Features())
	}
	put := func(remote, content string) {
		t.Helper()
		info := object.NewStaticObjectInfo(remote, time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC), int64(len(content)), true, nil, mem)
		if _, err := mem.Put(ctx, strings.NewReader(content), info); err != nil {
			t.Fatal(err)
		}
	}
	bucket := "esl-trash-test"
	put(bucket+"/dir/a.txt", "in a bucket")
	r := newRig(t, keeping, func(c *engine.Config) { c.Fs = mem })
	r.open("")
	r.open(bucket)
	r.open(bucket + "/dir")
	r.remove(bucket+"/dir/a.txt", false)
	if _, err := mem.NewObject(ctx, bucket+"/dir/a.txt"); err == nil {
		t.Fatal("still where it was")
	}
	got := r.deletedFiles()
	if len(got) != 1 || got[0].Path != bucket+"/dir/a.txt" || !strings.HasPrefix(got[0].ID, bucket+"/.enterspace/trash/") {
		t.Fatalf("listed %+v", got)
	}
	back, err := r.e.Restore(ctx, got[0].ID)
	if err != nil || back != bucket+"/dir/a.txt" {
		t.Fatalf("restore: %q %v", back, err)
	}
	if _, err := mem.NewObject(ctx, back); err != nil {
		t.Fatal(err)
	}
	if got := r.deletedFiles(); len(got) != 0 {
		t.Fatalf("still listed %+v", got)
	}
}

func TestRestoringPutsAFileBack(t *testing.T) {
	r := newRig(t, keeping)
	r.put("d/a.txt", "old")
	r.open("")
	r.open("d")
	r.remove("d/a.txt", false)
	r.remove("d", true)
	back, err := r.e.Restore(ctx, r.deletedFiles()[0].ID)
	if err != nil || back != "d/a.txt" {
		t.Fatalf("restore: %q %v", back, err)
	}
	r.wantSplit(map[string]string{"d/a.txt": "old"})
	r.pull()
	if _, ok := r.local.nodes["d"]; !ok {
		t.Fatal("the folder didn't come back to the drive")
	}
}

func TestRestoringNeverReplacesAFile(t *testing.T) {
	r := newRig(t, keeping)
	r.put("a.txt", "old")
	r.open("")
	r.remove("a.txt", false)
	r.put("a.txt", "new")
	back, err := r.e.Restore(ctx, r.deletedFiles()[0].ID)
	if err != nil || !regexp.MustCompile(`^a \(restored \w{4}\)\.txt$`).MatchString(back) {
		t.Fatalf("restore: %q %v", back, err)
	}
	r.wantSplit(map[string]string{"a.txt": "new", back: "old"})
}

func TestOnlyDeletedFilesCanBeRestored(t *testing.T) {
	r := newRig(t, keeping)
	r.put("a.txt", "a")
	r.put(".enterspace/manifests/m", "record")
	r.put("x/.enterspace/trash/2031-05-04_abcdef/y", "another drive's")
	for _, id := range []string{"", "a.txt", ".enterspace/manifests/m",
		".enterspace/trash/2031-05-04_abcdef/../../../a.txt",
		".enterspace/trash/2031-05-04_abcdef//a.txt",
		".enterspace/trash/notadate/a.txt",
		"x/.enterspace/trash/2031-05-04_abcdef/y",
		"../.enterspace/trash/2031-05-04_abcdef/y"} {
		if _, err := r.e.Restore(ctx, id); err == nil {
			t.Errorf("restored %q", id)
		}
	}
	if n, err := r.e.EmptyTrash(ctx, 0); n != 0 || err != nil {
		t.Fatalf("emptied %d, %v", n, err)
	}
	if got := len(r.server()); got != 3 {
		t.Fatalf("server: %v", r.server())
	}
}

func TestEmptyingRemovesOnlyWhatIsOldEnough(t *testing.T) {
	now := time.Date(2031, 5, 4, 13, 7, 0, 0, time.UTC)
	r := newRig(t, keeping, func(c *engine.Config) { c.Now = func() time.Time { return now } })
	r.put("old.txt", "old")
	r.put("edge.txt", "edge")
	r.put("new.txt", "new")
	r.put("keep.txt", "k")
	r.put(".enterspace/manifests/m", "record")
	r.open("")
	r.remove("old.txt", false)
	now = now.AddDate(0, 0, 10)
	r.remove("edge.txt", false)
	now = now.AddDate(0, 0, 30)
	r.remove("new.txt", false)
	live := map[string]string{"keep.txt": "k", ".enterspace/manifests/m": "record"}

	if n, err := r.e.EmptyTrash(ctx, -1); n != 0 || err != nil {
		t.Fatalf("never: %d %v", n, err)
	}
	if n, err := r.e.EmptyTrash(ctx, 30); n != 1 || err != nil {
		t.Fatalf("over 30 days: %d %v", n, err)
	}
	r.wantSplit(live, "edge.txt = edge", "new.txt = new")
	if n, err := r.e.EmptyTrash(ctx, 0); n != 2 || err != nil {
		t.Fatalf("all: %d %v", n, err)
	}
	r.wantSplit(live)
}

func TestAReadOnlyDriveLeavesDeletedFilesAlone(t *testing.T) {
	r := newRig(t, keeping, func(c *engine.Config) { c.ReadOnly = true })
	r.put(".enterspace/trash/2000-01-01_abcdef/a.txt", "a")
	if _, err := r.e.EmptyTrash(ctx, 0); !errors.Is(err, engine.ErrReadOnly) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := r.e.Restore(ctx, ".enterspace/trash/2000-01-01_abcdef/a.txt"); !errors.Is(err, engine.ErrReadOnly) {
		t.Fatalf("restore: %v", err)
	}
}

// A server that moves by copying can fail with the copy made. Retrying must
// not fill the trash with copies.
func TestRetryingAHalfDoneMoveMakesOneCopy(t *testing.T) {
	now := time.Date(2031, 5, 4, 13, 7, 0, 0, time.UTC)
	tries := 0
	r := newRig(t, keeping, func(c *engine.Config) {
		real := c.Fs
		ft := *real.Features()
		ft.Move = func(ctx context.Context, o fs.Object, remote string) (fs.Object, error) {
			tries++
			in, err := o.Open(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = in.Close() }()
			if _, err := real.Put(ctx, in, object.NewStaticObjectInfo(remote, o.ModTime(ctx), o.Size(), true, nil, real)); err != nil {
				return nil, err
			}
			return nil, errors.New("copied, but couldn't remove the original")
		}
		ft.Copy = nil
		c.Fs = &broken{Fs: real, features: &ft}
		c.Now = func() time.Time { return now }
	})
	r.put("a.txt", "precious")
	r.open("")
	r.ask("a.txt", false)
	delete(r.local.nodes, "a.txt")
	for range 4 {
		r.e.CommitDeletes(ctx, 0)
		now = now.Add(time.Minute)
	}
	if tries != 4 {
		t.Fatalf("tried %d times", tries)
	}
	r.wantSplit(map[string]string{"a.txt": "precious"}, "a.txt = precious")
}
