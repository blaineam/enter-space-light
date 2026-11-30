package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/blaineam/enter-space-light/internal/cloudfiles/engine"
)

// ask is Windows' delete request; gone is the item really leaving the folder.
func (r *rig) ask(rel string, dir bool) {
	r.t.Helper()
	if err := r.e.Deleting(ctx, rel, dir); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) commit() {
	r.t.Helper()
	if refused := r.e.CommitDeletes(ctx, 0); len(refused) > 0 {
		r.t.Fatalf("refused: %v", refused)
	}
}

// What Windows sends to recycle a file: delete, undelete, then a move.
func TestRecyclingDoesNotDeleteFromTheServer(t *testing.T) {
	r := newRig(t)
	r.put("online.txt", "never downloaded")
	r.open("")
	r.ask("online.txt", false)
	r.wantServer(map[string]string{"online.txt": "never downloaded"}) // asking changes nothing
	r.e.Undelete("online.txt")
	r.commit()
	r.wantServer(map[string]string{"online.txt": "never downloaded"})
}

// For a folder the shell asks about every file, takes the files back but not
// the folders, then moves the top folder.
func TestRecyclingAFolderDoesNotDeleteFromTheServer(t *testing.T) {
	r := newRig(t)
	r.put("album/a.txt", "a")
	r.put("album/deeper/b.txt", "b")
	r.open("")
	r.open("album")
	r.open("album/deeper")
	for _, f := range []string{"album/a.txt", "album/deeper/b.txt"} {
		r.ask(f, false)
		r.e.Undelete(f)
	}
	r.ask("album/deeper", true)
	r.ask("album", true)
	r.commit()            // everything is still here
	r.e.Undelete("album") // the move of the folder arrives
	r.commit()
	r.wantServer(map[string]string{"album/a.txt": "a", "album/deeper/b.txt": "b"})
}

func TestADeleteIsSentOnceTheFileIsReallyGone(t *testing.T) {
	r := newRig(t)
	r.put("d/a.txt", "a")
	r.put("d/b.txt", "b")
	r.open("")
	r.open("d")
	r.ask("d/a.txt", false)
	r.ask("d/b.txt", false)
	r.ask("d", true)
	r.commit()
	if len(r.server()) != 2 {
		t.Fatal("deleted while still here")
	}
	for _, p := range []string{"d/a.txt", "d/b.txt", "d"} {
		delete(r.local.nodes, p)
	}
	r.pull() // must not put them back before the delete is sent
	r.wantLocal()
	r.commit()
	r.wantServer(map[string]string{})
	if _, err := os.Stat(filepath.Join(r.root, "d")); err == nil {
		t.Fatal("the folder stayed")
	}
}

// Some programs delete the original and put the new version in its place.
func TestDeleteThenRecreateIsAnEdit(t *testing.T) {
	r := newRig(t)
	r.put("doc.txt", "v1")
	r.open("")
	r.ask("doc.txt", false)
	delete(r.local.nodes, "doc.txt")
	r.local.write("doc.txt", "v2")
	r.commit()
	r.push()
	r.wantServer(map[string]string{"doc.txt": "v2"})
}

func TestDeleteIsRefusedUpFrontWhenItWouldLoseSomething(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "alpha")
	r.open("")
	r.put("a.txt", "changed by someone else")
	if err := r.e.Deleting(ctx, "a.txt", false); !errors.Is(err, engine.ErrRemoteChanged) {
		t.Fatalf("got %v", err)
	}
	// Changed between the request and the delete: kept as well.
	r.pull()
	r.ask("a.txt", false)
	delete(r.local.nodes, "a.txt")
	r.put("a.txt", "changed again, just now")
	if refused := r.e.CommitDeletes(ctx, 0); !errors.Is(refused["a.txt"], engine.ErrRemoteChanged) {
		t.Fatalf("got %v", refused)
	}
	r.wantServer(map[string]string{"a.txt": "changed again, just now"})
}
