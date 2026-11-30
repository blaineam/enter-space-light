package engine_test

// Each test here is a way the engine once lost, damaged, hid or brought back
// a file (found by adversarial review), or guards one.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/rclone/rclone/backend/memory"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/lib/encoder"

	"github.com/blaineam/enter-space-light/internal/cloudfiles/engine"
)

func TestRenameOfAFileChangedElsewhereIsRefused(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "v1")
	r.open("")
	r.put("a.txt", "version two, written by a colleague")
	if err := r.e.Rename(ctx, "a.txt", "b.txt", false); !errors.Is(err, engine.ErrRemoteChanged) {
		t.Fatalf("got %v", err)
	}
	r.wantServer(map[string]string{"a.txt": "version two, written by a colleague"})
}

func TestRenamingAnUnsentFileLeavesTheServersNamesakeAlone(t *testing.T) {
	r := newRig(t)
	r.local.write("a.txt", "mine, never sent")
	r.put("a.txt", "someone else's")
	if err := r.e.Rename(ctx, "a.txt", "b.txt", false); err != nil {
		t.Fatal(err)
	}
	r.wantServer(map[string]string{"a.txt": "someone else's"})
}

func TestShortDownloadFails(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "tiny")
	r.open("")
	err := r.e.Fetch(ctx, "a.txt", 0, 4096, 4096, 4096, func(int64, []byte) error { return nil })
	if !errors.Is(err, engine.ErrStale) {
		t.Fatalf("got %v", err)
	}
}

// rewriting is a server that changes files as it receives them, as some
// document services do.
type rewriting struct{ fs.Fs }

type rewritingObject struct{ fs.Object }

func (o rewritingObject) Update(ctx context.Context, in io.Reader, src fs.ObjectInfo, opts ...fs.OpenOption) error {
	b, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	b = append(b, " [stamped by the server]"...)
	info := object.NewStaticObjectInfo(src.Remote(), src.ModTime(ctx), int64(len(b)), true, nil, nil)
	return o.Object.Update(ctx, bytes.NewReader(b), info)
}

func (f rewriting) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	es, err := f.Fs.List(ctx, dir)
	for i, en := range es {
		if o, ok := en.(fs.Object); ok {
			es[i] = rewritingObject{o}
		}
	}
	return es, err
}

func TestAFailedUploadCheckNeverDeletesTheServersFile(t *testing.T) {
	r := newRig(t, func(c *engine.Config) {
		c.Fs.Features().PartialUploads = false // uploads go straight to the file
		c.Fs = rewriting{c.Fs}
	})
	r.put("doc.txt", "original")
	r.open("")
	r.local.write("doc.txt", "my edit")
	for range 3 {
		if _, err := r.e.PushAll(ctx); err != nil {
			t.Fatal(err)
		}
		r.pull()
	}
	// One upload, still there; not repeated, not deleted.
	r.wantServer(map[string]string{"doc.txt": "my edit [stamped by the server]"})
	if r.local.read("doc.txt") != "my edit" || r.local.nodes["doc.txt"].state == engine.StateSynced {
		t.Fatal("this PC's copy must be kept, and not marked synced")
	}
	if len(r.e.Status().Errors) != 1 {
		t.Fatalf("the problem must be shown: %v", r.e.Status().Errors)
	}
}

// failMoves makes the server refuse renames whose destination matches.
func failMoves(f fs.Fs, match func(to string) bool) {
	real := f.Features().Move
	f.Features().Move = func(ctx context.Context, src fs.Object, to string) (fs.Object, error) {
		if match(to) {
			return nil, errors.New("the server failed")
		}
		return real(ctx, src, to)
	}
}

func failingRig(t *testing.T, bad *string) *rig {
	return newRig(t, func(c *engine.Config) {
		failed := map[string]bool{}
		failMoves(c.Fs, func(to string) bool {
			// Fail the first move to that name; putting things back works.
			if to == *bad && !failed[to] {
				failed[to] = true
				return true
			}
			return false
		})
	})
}

func TestFailedMovesLoseNothing(t *testing.T) {
	t.Run("upload over a file", func(t *testing.T) {
		bad := ""
		r := failingRig(t, &bad)
		r.put("doc.txt", "old")
		r.open("")
		r.local.write("doc.txt", "new version")
		bad = "doc.txt"
		if _, err := r.e.PushAll(ctx); err != nil {
			t.Fatal(err)
		}
		r.wantServer(map[string]string{"doc.txt": "old"})
		r.push()
		r.wantServer(map[string]string{"doc.txt": "new version"})
	})
	t.Run("rename over a file", func(t *testing.T) {
		bad := ""
		r := failingRig(t, &bad)
		r.put("src.txt", "source")
		r.put("keep.txt", "keep me")
		r.open("")
		bad = "keep.txt"
		if err := r.e.Rename(ctx, "src.txt", "keep.txt", false); err == nil {
			t.Fatal("succeeded")
		}
		r.wantServer(map[string]string{"src.txt": "source", "keep.txt": "keep me"})
	})
	t.Run("capitals only", func(t *testing.T) {
		bad := ""
		r := failingRig(t, &bad)
		r.put("readme.txt", "text")
		r.open("")
		bad = "README.txt"
		if err := r.e.Rename(ctx, "readme.txt", "README.txt", false); err == nil {
			t.Fatal("succeeded")
		}
		r.wantServer(map[string]string{"readme.txt": "text"})
	})
}

func TestFoldersAreNeverTakenForEditorFiles(t *testing.T) {
	r := newRig(t)
	r.put("Project/a.txt", "a")
	r.open("")
	r.open("Project")
	if err := r.e.Rename(ctx, "Project", "Project.partial", true); err != nil {
		t.Fatal(err)
	}
	r.wantServer(map[string]string{"Project.partial/a.txt": "a"})
	r.local.mkdir("old.tmp")
	r.local.write("old.tmp/b.txt", "b")
	delete(r.local.nodes, "Project")
	delete(r.local.nodes, "Project/a.txt")
	r.push()
	r.wantServer(map[string]string{"Project.partial/a.txt": "a", "old.tmp/b.txt": "b"})
}

func TestANewNamesakeInOtherCapitalsDoesNotTakeOver(t *testing.T) {
	f, err := fs.NewFs(ctx, ":memory:case-"+filepath.Base(t.TempDir())+fmt.Sprint(time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) {
		info := object.NewStaticObjectInfo(name, time.Now(), int64(len(content)), true, nil, nil)
		if _, err := f.Put(ctx, strings.NewReader(content), info); err != nil {
			t.Fatal(err)
		}
	}
	put("report.txt", "the one this PC has")
	r := newRig(t, func(c *engine.Config) { c.Fs = f })
	r.open("")
	put("Report.txt", "added by someone else, never shown here")
	r.pull()
	if got := r.local.read("report.txt"); got != "the one this PC has" {
		t.Fatalf("read %q", got)
	}
	if err := r.e.Delete(ctx, "report.txt", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.NewObject(ctx, "Report.txt"); err != nil {
		t.Fatal("deleted the wrong file:", err)
	}
	if _, err := f.NewObject(ctx, "report.txt"); err == nil {
		t.Fatal("didn't delete")
	}
}

func TestServerDeletedFolderWithABusyFileStaysDeleted(t *testing.T) {
	r := newRig(t)
	r.put("d/busy.txt", "busy")
	r.put("keep.txt", "k")
	r.open("")
	r.open("d")
	r.local.read("d/busy.txt")
	r.local.busy["d/busy.txt"] = true
	_ = os.RemoveAll(filepath.Join(r.root, "d"))
	for range 3 {
		r.pull()
		r.push()
	}
	r.wantServer(map[string]string{"keep.txt": "k"})
	r.local.busy = map[string]bool{}
	r.pull()
	r.pull()
	r.wantLocal("keep.txt")
}

// A folder renamed while another file uploads must not be recreated from the
// listing taken before.
func TestPushDoesNotUseAStaleListing(t *testing.T) {
	var s slow
	r := newRig(t, func(c *engine.Config) {
		s = slow{c.Local.(*memLocal), make(chan struct{}), make(chan struct{})}
		c.Local = s
	})
	r.local.write("big.bin", "huge")
	r.local.mkdir("zfolder")
	done := make(chan error, 1)
	go func() { _, err := r.e.PushAll(ctx); done <- err }()
	<-s.started
	// The user renames the folder before push gets to it.
	if err := r.e.Rename(ctx, "zfolder", "renamed", true); err != nil {
		t.Fatal(err)
	}
	r.local.nodes["renamed"] = r.local.nodes["zfolder"]
	delete(r.local.nodes, "zfolder")
	r.e.Settled("zfolder", "renamed")
	close(s.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.root, "zfolder")); err == nil {
		t.Fatal("the old folder name came back")
	}
}

// Renamed while the app wasn't running: a placeholder with no content under
// the new name can't be opened, and mustn't look like the real file.
func TestOfflineRenameOfAnOnlineOnlyFile(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "alpha")
	r.open("")
	r.local.nodes["moved.txt"] = r.local.nodes["a.txt"]
	delete(r.local.nodes, "a.txt")
	r.push()
	r.pull()
	r.wantLocal("a.txt")
	r.wantServer(map[string]string{"a.txt": "alpha"})
}

func TestSpaceIsNotFreedWithoutKnowingTheServerHasTheFile(t *testing.T) {
	r := newRig(t, func(c *engine.Config) { c.ReadOnly = true })
	r.put("a.txt", "alpha")
	r.open("")
	r.local.read("a.txt")
	r.store.Forget("a.txt")
	r.local.nodes["a.txt"].pin = engine.PinOnline
	r.push()
	if !r.local.nodes["a.txt"].onDisk {
		t.Fatal("released a copy with no record")
	}
}

func TestMissingIsOnlyBelievedAfterAWhile(t *testing.T) {
	now := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	r := newRig(t, func(c *engine.Config) {
		c.ConfirmAfter = 10 * time.Second
		c.Now = func() time.Time { return now }
	})
	r.put("a.txt", "alpha")
	r.put("k.txt", "k")
	r.open("")
	_ = os.Remove(filepath.Join(r.root, "a.txt"))
	r.pull()
	r.pull()
	r.wantLocal("a.txt", "k.txt")
	now = now.Add(11 * time.Second)
	r.pull()
	r.wantLocal("k.txt")
}

// Without a modification time in it, a same-size change on the server would
// go unnoticed and be overwritten.
func TestSameSizeChangeIsNoticedWhereTimesAreSlowToRead(t *testing.T) {
	r := newRig(t, func(c *engine.Config) { c.Fs.Features().SlowModTime = true })
	r.put("a.txt", "AAAA")
	r.open("")
	r.local.read("a.txt")
	r.put("a.txt", "BBBB")
	r.pull()
	if got := r.local.read("a.txt"); got != "BBBB" {
		t.Fatalf("still %q", got)
	}
}

func TestHiddenClutterDoesNotBlockAFolderDelete(t *testing.T) {
	r := newRig(t)
	r.put("d/.DS_Store", "x")
	r.open("")
	r.open("d")
	if err := r.e.Delete(ctx, "d", true); err != nil {
		t.Fatal(err)
	}
	r.wantServer(map[string]string{})
}

func TestReopenAfterLostRecords(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "alpha")
	r.open("")
	s, _ := engine.OpenStore("")
	f, err := fs.NewFs(ctx, r.root)
	if err != nil {
		t.Fatal(err)
	}
	r.e = engine.New(engine.Config{Fs: f, Local: r.local, Store: s, Encoding: encoder.Base})
	if err := r.e.Reopen(); err != nil {
		t.Fatal(err)
	}
	r.put("new.txt", "added since")
	r.pull()
	r.wantLocal("a.txt", "new.txt")
}
