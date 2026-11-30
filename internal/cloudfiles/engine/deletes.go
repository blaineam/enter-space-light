package engine

import (
	"context"
	"path"
	"sort"
	"time"
)

// Windows asking whether something may be deleted is not the thing being
// deleted. To put a file in the Recycle Bin the shell first asks to delete it,
// takes that back ("undelete"), and then moves it; the move can still be
// refused. So a request is only approved here. The server is changed once the
// item has really gone from this computer and stayed gone. If anything goes
// wrong the server keeps it and it reappears.

// giveUp is how long an approved delete may take to happen (a program can
// hold the file open) before it is taken not to be happening.
const giveUp = time.Minute

type deletion struct {
	dir   bool
	asked time.Time
	order int
}

// Deleting is Windows asking to delete rel. An error refuses.
func (e *Engine) Deleting(ctx context.Context, rel string, isDir bool) error {
	if !Ignored(path.Base(rel), isDir) {
		if err := e.mayDelete(ctx, rel, isDir); err != nil {
			return err
		}
	}
	e.failMu.Lock()
	defer e.failMu.Unlock()
	e.deletes++
	e.deleting[rel] = deletion{dir: isDir, asked: e.c.Now(), order: e.deletes}
	return nil
}

func (e *Engine) mayDelete(ctx context.Context, rel string, isDir bool) error {
	rec, known := e.c.Store.Get(rel)
	r, err := e.stat(ctx, rel)
	if err != nil {
		return err // the server can't be asked: nothing may be removed
	}
	switch {
	case r == nil:
		return nil
	case e.c.ReadOnly:
		return ErrReadOnly
	case r.dir != isDir:
		return ErrRemoteChanged
	case !isDir && (!known || !samePrint(rec.Print, e.print(ctx, r.obj))):
		return ErrRemoteChanged
	}
	// Whether a folder is empty is only known when its turn comes, after
	// what is in it.
	return nil
}

// Undelete cancels approved deletes of rel and of anything in it: Windows
// took the request back, or is moving the item instead.
func (e *Engine) Undelete(rel string) {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	for p := range e.deleting {
		if under(p, rel) {
			delete(e.deleting, p)
		}
	}
}

// beingDeleted reports whether rel, or a folder it is in, awaits deletion.
func (e *Engine) beingDeleted(rel string) bool {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	for p := range e.deleting {
		if under(rel, p) {
			return true
		}
	}
	return false
}

// DeletesPending reports how many approved deletes haven't been settled.
func (e *Engine) DeletesPending() int {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	return len(e.deleting)
}

// CommitDeletes removes from the server what has really been deleted here,
// for requests at least wait old. It returns the paths the server refused,
// with why.
func (e *Engine) CommitDeletes(ctx context.Context, wait time.Duration) map[string]error {
	e.deleteMu.Lock()
	defer e.deleteMu.Unlock()
	e.failMu.Lock()
	var due []string
	for p, d := range e.deleting {
		if e.c.Now().Sub(d.asked) >= wait {
			due = append(due, p)
		}
	}
	// In the order asked: what is in a folder before the folder.
	sort.Slice(due, func(i, j int) bool { return e.deleting[due[i]].order < e.deleting[due[j]].order })
	e.failMu.Unlock()

	refused := map[string]error{}
	for _, rel := range due {
		e.failMu.Lock()
		d, still := e.deleting[rel]
		e.failMu.Unlock()
		if !still {
			continue
		}
		l, there, err := e.c.Local.Stat(rel)
		switch {
		case err != nil:
			// Can't tell, so don't. Look again.
			if e.c.Now().Sub(d.asked) >= giveUp {
				e.dropDelete(rel, d)
			}
		case there:
			// A new item under the name (an editor's save) means the old
			// one went and this is its new version: an ordinary edit.
			if l.State == StateNew || e.c.Now().Sub(d.asked) >= giveUp {
				e.dropDelete(rel, d)
			}
		default:
			if !e.stillWanted(rel, d) {
				continue
			}
			if err := e.Delete(ctx, rel, d.dir); err != nil {
				refused[rel] = err
			}
			e.dropDelete(rel, d)
		}
	}
	return refused
}

func (e *Engine) stillWanted(rel string, d deletion) bool {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	now, ok := e.deleting[rel]
	return ok && now.order == d.order
}

func (e *Engine) dropDelete(rel string, d deletion) {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	if now, ok := e.deleting[rel]; ok && now.order == d.order {
		delete(e.deleting, rel)
	}
}
