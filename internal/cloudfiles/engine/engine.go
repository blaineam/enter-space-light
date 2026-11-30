package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/lib/encoder"
	"golang.org/x/text/unicode/norm"
)

// Errors that refuse a user's delete or rename.
var (
	ErrStale         = errors.New("the server has a newer version; try again in a moment")
	ErrReadOnly      = errors.New("this drive is read-only")
	ErrRemoteChanged = errors.New("it was changed on the server; look again before removing it")
	ErrNotEmpty      = errors.New("the folder on the server still has items in it")
	ErrExists        = errors.New("the server already has a different item with that name")
)

// saveWindow is how long a path is left alone while an editor is saving over
// it, and completionWindow how long while Windows finishes a delete or rename
// (in case it never says it has).
const (
	saveWindow       = 30 * time.Second
	completionWindow = 30 * time.Second
)

// errConflicted tells push that a conflict copy was made.
var errConflicted = errors.New("kept both versions")

// partSuffix names uploads in progress on remotes that show partial files.
const partSuffix = ".esl-partial"

// Config wires an Engine.
type Config struct {
	Fs       fs.Fs
	Local    Local
	Store    *Store
	ReadOnly bool
	// Encoding makes remote names legal in the local folder.
	Encoding encoder.MultiEncoder
	// Settle is how long a file must be left alone before it is uploaded.
	Settle time.Duration
	// Device names this computer in the names of conflict copies.
	Device string
	Logf   func(format string, args ...any)
	Now    func() time.Time
}

// Engine syncs one folder with one remote.
type Engine struct {
	c Config
	// mu serialises listings and their results with deletes and renames. It
	// is never held while a file is transferred; claims cover that.
	mu      sync.Mutex
	claims  *claims
	pushMu  sync.Mutex     // one push pass at a time
	missing map[string]int // consecutive good listings an item was absent from
	failed  map[string]string
	skipped map[string]bool
	pending atomic.Int32
	// again is set when something was left for later.
	again atomic.Bool

	failMu sync.Mutex
}

// New builds an engine.
func New(c Config) *Engine {
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Device == "" {
		c.Device = "this computer"
	}
	return &Engine{c: c, missing: map[string]int{}, claims: newClaims(), failed: map[string]string{}, skipped: map[string]bool{}}
}

// ---- names ----

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func parent(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[:i]
	}
	return ""
}

// fold is how Windows compares names: without regard to case.
func fold(name string) string { return strings.ToLower(norm.NFC.String(name)) }

// remotePath turns a local path into the remote's names.
func (e *Engine) remotePath(rel string) string {
	if rel == "" {
		return ""
	}
	parts := strings.Split(rel, "/")
	for i := range parts {
		parts[i] = e.c.Encoding.ToStandardName(parts[i])
	}
	return strings.Join(parts, "/")
}

// Ignored reports names that are never uploaded: editors' scratch files, what
// Windows scatters around, and Enter Space's own records.
func Ignored(name string) bool {
	l := strings.ToLower(name)
	switch l {
	case "desktop.ini", "thumbs.db", ".ds_store", ".enterspace", "$recycle.bin", "system volume information":
		return true
	}
	if strings.HasPrefix(l, "~$") || strings.HasPrefix(l, ".~lock.") || strings.HasSuffix(l, partSuffix) {
		return true
	}
	if strings.HasPrefix(l, "~") && strings.HasSuffix(l, ".tmp") {
		return true
	}
	return strings.HasSuffix(l, ".tmp") || strings.HasSuffix(l, ".crdownload") || strings.HasSuffix(l, ".partial")
}

// ---- status ----

// Status is what the app shows about a drive.
type Status struct {
	// Pending counts changes still waiting to be uploaded.
	Pending int
	// Errors maps paths to why they couldn't be synced.
	Errors map[string]string
}

// Status returns the current state. It never waits for a sync in progress.
func (e *Engine) Status() Status {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	out := Status{Pending: int(e.pending.Load()), Errors: make(map[string]string, len(e.failed))}
	for k, v := range e.failed {
		out.Errors[k] = v
	}
	return out
}

func (e *Engine) result(rel string, err error) {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	switch {
	case err == nil:
		delete(e.failed, rel)
	case errors.Is(err, ErrBusy) || errors.Is(err, ErrChanged):
		e.again.Store(true)
	default:
		if e.failed[rel] != err.Error() {
			e.c.Logf("sync %q: %v", rel, err)
		}
		e.failed[rel] = err.Error()
		e.again.Store(true)
	}
}

// ---- remote ----

type remoteItem struct {
	name string // local name
	dir  bool
	size int64
	mod  time.Time
	obj  fs.Object
}

func (r remoteItem) placeholder() Placeholder {
	return Placeholder{Name: r.name, Dir: r.dir, Size: r.size, ModTime: r.mod}
}

func (e *Engine) print(ctx context.Context, o fs.Object) string {
	return fs.Fingerprint(ctx, o, true)
}

func (e *Engine) skip(rel, why string) {
	e.failMu.Lock()
	defer e.failMu.Unlock()
	if !e.skipped[rel] {
		e.skipped[rel] = true
		e.c.Logf("not shown: %q %s", rel, why)
	}
}

// list reads one remote folder, keyed by folded local name.
func (e *Engine) list(ctx context.Context, dir string) (map[string]remoteItem, error) {
	entries, err := e.c.Fs.List(ctx, e.remotePath(dir))
	if err != nil {
		return nil, err
	}
	out := make(map[string]remoteItem, len(entries))
	for _, en := range entries {
		base := path.Base(en.Remote())
		name := e.c.Encoding.FromStandardName(base)
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || Ignored(name) {
			continue
		}
		it := remoteItem{name: name, mod: en.ModTime(ctx)}
		switch x := en.(type) {
		case fs.Directory:
			it.dir = true
		case fs.Object:
			it.obj, it.size = x, x.Size()
			if it.size < 0 {
				e.skip(join(dir, name), "has no fixed size (an online document); open it on the provider's website")
				continue
			}
		default:
			continue
		}
		k := fold(name)
		if prev, dup := out[k]; dup {
			// Keep the same one every time, whatever order they come in.
			e.skip(join(dir, name), "differs only in capital letters from another item")
			if prev.name <= it.name {
				continue
			}
		}
		out[k] = it
	}
	return out, nil
}

// stat looks one path up on the remote: (nil, nil) means it isn't there.
func (e *Engine) stat(ctx context.Context, rel string) (*remoteItem, error) {
	items, err := e.list(ctx, parent(rel))
	if errors.Is(err, fs.ErrorDirNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if it, ok := items[fold(path.Base(rel))]; ok {
		return &it, nil
	}
	return nil, nil
}

// ---- remote → local ----

// Populate lists a folder Windows is opening for the first time. It reads
// only the server, never the local folder (that would call back into Windows
// while it waits), and takes no locks.
func (e *Engine) Populate(ctx context.Context, dir string) ([]Placeholder, error) {
	items, err := e.list(ctx, dir)
	if err != nil {
		return nil, err
	}
	out := make([]Placeholder, 0, len(items))
	for _, it := range items {
		p := it.placeholder()
		if !it.dir {
			p.Print = e.print(ctx, it.obj)
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Populated records which of them now exist. It is only given the ones
// Windows actually created.
func (e *Engine) Populated(dir string, shown []Placeholder) {
	for _, p := range shown {
		e.c.Store.Put(join(dir, p.Name), Record{Dir: p.Dir, Print: p.Print})
	}
	e.c.Store.Put(dir, Record{Dir: true, Listed: true})
	_ = e.c.Store.Save()
}

// Pull brings one folder up to date with the remote.
func (e *Engine) Pull(ctx context.Context, dir string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.pull(ctx, dir)
	if serr := e.c.Store.Save(); err == nil {
		err = serr
	}
	return err
}

// PullAll refreshes every folder that has been opened, parents first.
func (e *Engine) PullAll(ctx context.Context) error {
	var first error
	for _, dir := range e.c.Store.ListedDirs() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if dir != "" {
			if r, ok := e.c.Store.Get(dir); !ok || !r.Listed {
				continue // removed while refreshing its parent
			}
		}
		err := e.Pull(ctx, dir)
		// A folder removed on the server: its parent's listing decides.
		if dir != "" && errors.Is(err, fs.ErrorDirNotFound) {
			e.again.Store(true)
			continue
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (e *Engine) pull(ctx context.Context, dir string) error {
	items, err := e.list(ctx, dir)
	if err != nil {
		// Including "folder not found": the parent's listing decides whether
		// a folder is gone. For the root it usually means the remote is
		// unavailable.
		return fmt.Errorf("listing %q: %w", dir, err)
	}
	local, err := e.c.Local.List(dir)
	if err != nil {
		return err
	}
	byName := make(map[string]Entry, len(local))
	for _, l := range local {
		byName[fold(l.Name)] = l
	}

	var create []remoteItem
	for k, it := range items {
		l, ok := byName[k]
		if !ok {
			if e.leaveAlone(join(dir, it.name)) {
				continue
			}
			create = append(create, it)
			continue
		}
		rel := join(dir, l.Name)
		delete(e.missing, rel)
		if l.State != StateSynced || l.Dir != it.dir || e.leaveAlone(rel) {
			continue // Push deals with it
		}
		rec, known := e.c.Store.Get(rel)
		if it.dir {
			if !known {
				e.c.Store.Put(rel, Record{Dir: true})
			}
			continue
		}
		now := e.print(ctx, it.obj)
		switch {
		case known && rec.Print == now:
		case !known && l.Size == it.size && sameTime(l.ModTime, it.mod, e.c.Fs.Precision()):
			e.c.Store.Put(rel, Record{Print: now})
		default:
			err := e.c.Local.Refresh(rel, it.placeholder())
			if err == nil {
				e.c.Store.Put(rel, Record{Print: now})
			}
			e.result(rel, err)
		}
	}

	if len(create) > 0 {
		ps := make([]Placeholder, len(create))
		for i, it := range create {
			ps[i] = it.placeholder()
		}
		if err := e.c.Local.Create(dir, ps); err != nil {
			return err
		}
		for _, it := range create {
			rel := join(dir, it.name)
			delete(e.missing, rel)
			if it.dir {
				e.c.Store.Put(rel, Record{Dir: true})
			} else {
				e.c.Store.Put(rel, Record{Print: e.print(ctx, it.obj)})
			}
		}
	}

	for k, l := range byName {
		if _, ok := items[k]; ok || Ignored(l.Name) {
			continue
		}
		rel := join(dir, l.Name)
		if e.leaveAlone(rel) {
			continue
		}
		rec, known := e.c.Store.Get(rel)
		// Only something we know the server had, and that has nothing
		// unsent here, can be treated as removed on the server.
		if !known || l.State != StateSynced || rec.Dir != l.Dir {
			continue
		}
		e.missing[rel]++
		if e.missing[rel] < 2 {
			e.again.Store(true)
			continue
		}
		if l.Dir {
			e.evictTree(rel)
		} else {
			err := e.c.Local.Evict(rel)
			if err == nil {
				e.c.Store.Forget(rel)
				delete(e.missing, rel)
			}
			e.result(rel, err)
		}
	}
	return nil
}

// evictTree removes a folder the server no longer has, keeping anything that
// hasn't been uploaded. If something is kept, the folder's record is dropped
// so Push puts the folder (and what is kept) back on the server.
func (e *Engine) evictTree(dir string) {
	// Object stores have no real folders: an empty one made here is simply
	// not listed, and must not be removed for that.
	emptyOK := !e.c.Fs.Features().CanHaveEmptyDirectories
	if r, ok := e.c.Store.Get(dir); ok && r.Listed {
		children, err := e.c.Local.List(dir)
		if err != nil {
			e.result(dir, err)
			return
		}
		if len(children) == 0 && emptyOK {
			delete(e.missing, dir)
			return
		}
		for _, c := range children {
			rel := join(dir, c.Name)
			_, known := e.c.Store.Get(rel)
			if !known || c.State != StateSynced {
				continue
			}
			if c.Dir {
				e.evictTree(rel)
			} else if err := e.c.Local.Evict(rel); err == nil {
				e.c.Store.Forget(rel)
			}
		}
	} else if emptyOK {
		delete(e.missing, dir)
		return
	}
	err := e.c.Local.Evict(dir)
	delete(e.missing, dir)
	if err == nil {
		e.c.Store.Forget(dir)
		return
	}
	e.c.Logf("keeping %q: it has files that haven't been uploaded", dir)
	e.c.Store.Forget(dir)
	e.again.Store(true)
}

func sameTime(a, b time.Time, precision time.Duration) bool {
	if precision == fs.ModTimeNotSupported {
		return true
	}
	if precision < 2*time.Second {
		precision = 2 * time.Second
	}
	d := a.Sub(b)
	return d < precision && d > -precision
}

// ---- local → remote ----

// Push uploads what changed in dir, and below it when deep is set. It reports
// whether anything was left for later.
func (e *Engine) Push(ctx context.Context, dir string, deep bool) (again bool, err error) {
	e.pushMu.Lock()
	defer e.pushMu.Unlock()
	e.again.Store(false)
	err = e.push(ctx, dir, deep)
	if serr := e.c.Store.Save(); err == nil {
		err = serr
	}
	return e.again.Load(), err
}

// PushAll uploads every pending change in the folders that have been opened.
func (e *Engine) PushAll(ctx context.Context) (again bool, err error) {
	return e.Push(ctx, "", true)
}

func (e *Engine) push(ctx context.Context, dir string, deep bool) error {
	local, err := e.c.Local.List(dir)
	if err != nil {
		return err
	}
	for _, l := range local {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel := join(dir, l.Name)
		if Ignored(l.Name) {
			continue
		}
		if e.claims.isHeld(e.c.Now(), rel) {
			e.again.Store(true)
			continue
		}
		rec, known := e.c.Store.Get(rel)
		if l.Dir {
			if !e.c.ReadOnly && (l.State == StateNew || !known) {
				if err := e.claimed(ctx, rel, func() error { return e.pushDir(ctx, rel) }); err != nil {
					e.result(rel, err)
					continue
				}
				e.result(rel, nil)
				rec, _ = e.c.Store.Get(rel)
			}
			// A folder never opened has nothing of ours in it, and listing
			// it would download its listing. A new one is always walked.
			if l.State == StateNew || deep && rec.Listed {
				if err := e.push(ctx, rel, true); err != nil {
					e.result(rel, err)
				}
			}
			continue
		}
		if l.State == StateSynced && l.Pin == PinDefault && (known || !l.OnDisk) {
			continue
		}
		err := e.claimed(ctx, rel, func() error { return e.pushItem(ctx, rel) })
		if errors.Is(err, errConflicted) {
			// Show the server's version under the original name.
			err = e.Pull(ctx, dir)
		}
		e.result(rel, err)
	}
	return nil
}

func (e *Engine) claimed(ctx context.Context, rel string, f func() error) error {
	release, err := e.claims.acquire(ctx, rel)
	if err != nil {
		return err
	}
	defer release()
	return f()
}

// pushItem handles one file, looking at it again now that it is claimed.
func (e *Engine) pushItem(ctx context.Context, rel string) error {
	l, ok, err := e.c.Local.Stat(rel)
	if err != nil || !ok || l.Dir || e.claims.isHeld(e.c.Now(), rel) {
		return err
	}
	e.applyPin(rel, l)
	if e.c.ReadOnly {
		return nil
	}
	rec, known := e.c.Store.Get(rel)
	// A synced file the records don't know was renamed while we weren't
	// running, or the records were lost. Without its content here there is
	// nothing to upload.
	if l.State == StateSynced && (known || !l.OnDisk) {
		return nil
	}
	return e.pushFile(ctx, rel, l, rec, known && !rec.Dir)
}

func (e *Engine) applyPin(rel string, l Entry) {
	switch {
	case l.Pin == PinKeep && !l.OnDisk:
		e.result(rel, e.c.Local.Download(rel))
	case l.Pin == PinOnline && l.HasData && l.State == StateSynced:
		e.result(rel, e.c.Local.Release(rel))
	}
}

func (e *Engine) pushDir(ctx context.Context, rel string) error {
	r, err := e.stat(ctx, rel)
	if err != nil {
		return err
	}
	if r != nil && !r.dir {
		return fmt.Errorf("the server has a file called %q where this computer has a folder", rel)
	}
	fresh := r == nil
	if fresh {
		if err := operations.Mkdir(ctx, e.c.Fs, e.remotePath(rel)); err != nil {
			return err
		}
	}
	if err := e.c.Local.CommitDir(rel); err != nil {
		return err
	}
	// A folder that already existed on the server needs a pull to show what
	// else is in it; marking it listed makes that happen.
	e.c.Store.Put(rel, Record{Dir: true, Listed: true})
	return nil
}

// pushFile uploads one changed file. base is what the server had when this
// computer's copy was last in step with it.
func (e *Engine) pushFile(ctx context.Context, rel string, l Entry, base Record, hasBase bool) error {
	if wait := e.c.Settle - e.c.Now().Sub(l.ModTime); e.c.Settle > 0 && wait > 0 && wait <= e.c.Settle {
		e.again.Store(true)
		return nil
	}
	e.pending.Add(1)
	defer e.pending.Add(-1)

	if l.State == StateModified && !l.OnDisk {
		// Partly downloaded and then written to: fetch the rest first.
		if err := e.c.Local.Download(rel); err != nil {
			return err
		}
	}
	r, err := e.stat(ctx, rel)
	if err != nil {
		return err
	}
	switch {
	case r == nil: // new, or removed on the server: the local edit wins
	case r.dir:
		return fmt.Errorf("the server has a folder called %q where this computer has a file", rel)
	case hasBase && e.print(ctx, r.obj) == base.Print: // only changed here
	default:
		same, err := e.sameContent(ctx, rel, r)
		if err != nil {
			return err
		}
		if same != nil {
			if err := e.c.Local.Commit(rel, *same); err != nil {
				return err
			}
			e.c.Store.Put(rel, Record{Print: e.print(ctx, r.obj)})
			return nil
		}
		return e.conflict(ctx, rel)
	}
	remote := e.remotePath(rel)
	if r != nil {
		remote = r.obj.Remote() // keep the server's capital letters
	}
	return e.upload(ctx, rel, remote, r)
}

// sameContent returns the local file's stamp if it provably matches the
// server's copy (size and a checksum, or size and time when the server has
// no checksum).
func (e *Engine) sameContent(ctx context.Context, rel string, r *remoteItem) (*Stamp, error) {
	src, err := e.c.Local.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	if src.Size != r.size {
		return nil, nil
	}
	match, checked, err := hashMatches(ctx, src, r.obj)
	if err != nil {
		return nil, err
	}
	if checked && !match {
		return nil, nil
	}
	if !checked && (e.c.Fs.Precision() == fs.ModTimeNotSupported || !sameTime(src.ModTime, r.mod, e.c.Fs.Precision())) {
		return nil, nil
	}
	return &src.Stamp, nil
}

// conflict keeps both versions: this computer's under a new name (uploaded),
// the server's under the original name (shown by the next pull).
func (e *Engine) conflict(ctx context.Context, rel string) error {
	dir, name := parent(rel), path.Base(rel)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	stamp := e.c.Now().Format("2006-01-02 15.04")
	var aside string
	for i := 1; ; i++ {
		n := ""
		if i > 1 {
			n = fmt.Sprintf(" %d", i)
		}
		aside = fmt.Sprintf("%s (conflict, %s %s%s)%s", stem, e.c.Device, stamp, n, ext)
		_, exists, err := e.c.Local.Stat(join(dir, aside))
		if err != nil {
			return err
		}
		r, err := e.stat(ctx, join(dir, aside))
		if err != nil {
			return err
		}
		if !exists && r == nil {
			break
		}
		if i > 50 {
			return errors.New("too many conflict copies")
		}
	}
	if err := e.c.Local.MoveAside(rel, aside); err != nil {
		return err
	}
	e.c.Store.Forget(rel)
	e.c.Logf("%q changed here and on the server: kept this computer's copy as %q", rel, aside)
	if err := e.upload(ctx, join(dir, aside), e.remotePath(join(dir, aside)), nil); err != nil {
		e.result(join(dir, aside), err)
	}
	e.again.Store(true)
	return errConflicted
}

func (e *Engine) upload(ctx context.Context, rel, remote string, existing *remoteItem) error {
	src, err := e.c.Local.Open(rel)
	if err != nil {
		return err
	}
	closed := false
	closeSrc := func() {
		if !closed {
			closed = true
			_ = src.Close()
		}
	}
	defer closeSrc()

	// Where a half-sent file would be visible, send it under a temporary
	// name so an interrupted upload can't damage the old copy.
	target := remote
	feats := e.c.Fs.Features()
	viaTemp := feats.PartialUploads && feats.Move != nil
	if viaTemp {
		target = remote + partSuffix
	}
	obj, err := operations.RcatSize(ctx, e.c.Fs, target, io.NopCloser(src), src.Size, src.ModTime, nil)
	if err != nil {
		return err
	}
	if obj == nil {
		return errors.New("the server didn't confirm the upload")
	}
	if viaTemp {
		var old fs.Object
		if existing != nil {
			old = existing.obj
		}
		obj, err = operations.Move(ctx, e.c.Fs, old, remote, obj)
		if err != nil {
			return err
		}
		if obj == nil {
			if obj, err = e.c.Fs.NewObject(ctx, remote); err != nil {
				return err
			}
		}
	}
	// The record is the uploaded version even if the file changed again:
	// otherwise the next upload would look like a conflict.
	e.c.Store.Put(rel, Record{Print: e.print(ctx, obj)})
	stamp := src.Stamp
	closeSrc()
	return e.c.Local.Commit(rel, stamp)
}

// ---- Explorer's deletes and renames ----

// Delete removes an item from the server because someone deleted it here.
// An error refuses the delete, so the item stays.
func (e *Engine) Delete(ctx context.Context, rel string, isDir bool) (err error) {
	release, err := e.claims.acquire(ctx, rel)
	if err != nil {
		return err
	}
	defer release()
	e.mu.Lock()
	defer e.mu.Unlock()
	defer func() {
		if err == nil {
			// Windows removes the item after we agree; until it says it
			// has, it must not be mistaken for something new.
			e.claims.set(e.claims.pending, e.c.Now().Add(completionWindow), rel)
		}
		_ = e.c.Store.Save()
	}()
	base := path.Base(rel)
	if Ignored(base) {
		return nil
	}
	rec, known := e.c.Store.Get(rel)
	r, err := e.stat(ctx, rel)
	if err != nil {
		return err
	}
	if r == nil {
		e.c.Store.Forget(rel)
		return nil
	}
	if e.c.ReadOnly {
		return ErrReadOnly
	}
	if r.dir != isDir {
		return ErrRemoteChanged
	}
	if isDir {
		// Never a recursive delete. Explorer removes the contents first, one
		// by one; whatever is left is something nobody saw here.
		items, err := e.c.Fs.List(ctx, e.remotePath(rel))
		if err != nil && !errors.Is(err, fs.ErrorDirNotFound) {
			return err
		}
		if len(items) > 0 {
			e.again.Store(true)
			return ErrNotEmpty
		}
		if err := operations.Rmdir(ctx, e.c.Fs, e.remotePath(rel)); err != nil && !errors.Is(err, fs.ErrorDirNotFound) {
			return err
		}
		e.c.Store.Forget(rel)
		return nil
	}
	if !known || rec.Print != e.print(ctx, r.obj) {
		return ErrRemoteChanged
	}
	if err := operations.DeleteFile(ctx, r.obj); err != nil {
		return err
	}
	e.c.Store.Forget(rel)
	return nil
}

// Rename moves an item on the server because someone renamed or moved it
// within the folder. An error refuses it.
func (e *Engine) Rename(ctx context.Context, from, to string, isDir bool) (err error) {
	release, err := e.claims.acquire(ctx, from, to)
	if err != nil {
		return err
	}
	defer release()
	e.mu.Lock()
	defer e.mu.Unlock()
	// An editor moving the original out of the way before saving.
	saving := Ignored(path.Base(to)) && !Ignored(path.Base(from))
	defer func() {
		if err == nil {
			if saving {
				e.claims.set(e.claims.saving, e.c.Now().Add(saveWindow), from)
			} else {
				e.claims.clear(e.claims.saving, to) // the save has landed
				e.claims.set(e.claims.pending, e.c.Now().Add(completionWindow), from, to)
			}
		}
		_ = e.c.Store.Save()
	}()

	if saving {
		// An editor moving the original out of the way before saving, or
		// similar. The server keeps the original, and its record stays, so
		// the new version uploads as an ordinary edit.
		return nil
	}
	if Ignored(path.Base(from)) {
		e.c.Store.Forget(from)
		return nil // never uploaded; Push picks it up under the new name
	}
	src, err := e.stat(ctx, from)
	if err != nil {
		return err
	}
	if src == nil {
		e.c.Store.Move(from, to) // not uploaded yet
		return nil
	}
	if e.c.ReadOnly {
		return ErrReadOnly
	}
	caseOnly := fold(from) == fold(to)
	var dst *remoteItem
	if !caseOnly {
		if dst, err = e.stat(ctx, to); err != nil {
			return err
		}
	}
	if isDir {
		if dst != nil {
			return ErrExists
		}
		move := operations.DirMove
		if caseOnly {
			move = operations.DirMoveCaseInsensitive
		}
		if err := move(ctx, e.c.Fs, e.remotePath(from), e.remotePath(to)); err != nil {
			return err
		}
		e.c.Store.Move(from, to)
		return nil
	}
	var old fs.Object
	if dst != nil {
		// Replacing a file is only allowed for the version seen here.
		rec, known := e.c.Store.Get(to)
		if dst.dir || !known || rec.Print != e.print(ctx, dst.obj) {
			return ErrExists
		}
		old = dst.obj
	}
	var moved fs.Object
	if caseOnly {
		// Two steps, for servers that think both names are the same file.
		tmp, err := operations.Move(ctx, e.c.Fs, nil, e.remotePath(to)+partSuffix, src.obj)
		if err != nil {
			return err
		}
		moved, err = operations.Move(ctx, e.c.Fs, nil, e.remotePath(to), tmp)
		if err != nil {
			return err
		}
	} else if moved, err = operations.Move(ctx, e.c.Fs, old, e.remotePath(to), src.obj); err != nil {
		return err
	}
	rec, known := e.c.Store.Get(from)
	e.c.Store.Move(from, to)
	if moved == nil {
		if moved, err = e.c.Fs.NewObject(ctx, e.remotePath(to)); err != nil {
			return nil // moved; the next pull records it
		}
	}
	if known && rec.Print != "" {
		e.c.Store.Put(to, Record{Print: e.print(ctx, moved)})
	}
	return nil
}

// Settled is called when Windows has finished a delete or rename.
func (e *Engine) Settled(rels ...string) { e.claims.clear(e.claims.pending, rels...) }

// leaveAlone reports whether a listing must not touch rel right now.
func (e *Engine) leaveAlone(rel string) bool {
	return e.claims.claimed(rel) || e.claims.isHeld(e.c.Now(), rel)
}

// Opened reports whether a folder has been listed here.
func (e *Engine) Opened(dir string) bool {
	r, ok := e.c.Store.Get(dir)
	return ok && r.Dir && r.Listed
}

// Unconfirmed reports whether something missing from one listing is waiting
// for a second.
func (e *Engine) Unconfirmed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.missing) > 0
}

// ---- downloads ----

// object finds a file to download: directly when the remote knows it by that
// name, by listing its folder when only the capital letters differ.
func (e *Engine) object(ctx context.Context, rel string) (fs.Object, error) {
	obj, err := e.c.Fs.NewObject(ctx, e.remotePath(rel))
	if err == nil {
		return obj, nil
	}
	r, serr := e.stat(ctx, rel)
	if serr != nil {
		return nil, serr
	}
	if r == nil || r.dir {
		return nil, fs.ErrorObjectNotFound
	}
	return r.obj, nil
}

// Fetch streams part of a file. write receives consecutive chunks, each a
// multiple of align bytes long except the one that ends the file.
func (e *Engine) Fetch(ctx context.Context, rel string, offset, length int64, align, chunk int, write func(off int64, b []byte) error) error {
	// Deliberately without e.mu: reading must not wait for an upload.
	rec, known := e.c.Store.Get(rel)
	obj, err := e.object(ctx, rel)
	if err != nil {
		e.again.Store(true)
		return err
	}
	if known && rec.Print != e.print(ctx, obj) {
		// The placeholder describes another version; mixing them would
		// corrupt the file.
		return ErrStale
	}
	size := obj.Size()
	start := offset - offset%int64(align)
	end := offset + length
	if rem := end % int64(align); rem != 0 {
		end += int64(align) - rem
	}
	if length < 0 || end > size {
		end = size
	}
	if start >= end {
		return nil
	}
	in, err := operations.Open(ctx, obj, &fs.RangeOption{Start: start, End: end - 1})
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	chunk -= chunk % align
	buf := make([]byte, chunk)
	for pos := start; pos < end; {
		n := int(min(int64(chunk), end-pos))
		if _, err := io.ReadFull(in, buf[:n]); err != nil {
			return fmt.Errorf("downloading %q: %w", rel, err)
		}
		if err := write(pos, buf[:n]); err != nil {
			return err
		}
		pos += int64(n)
	}
	return nil
}
