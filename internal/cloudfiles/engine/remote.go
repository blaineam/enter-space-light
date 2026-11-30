package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/lib/random"
)

// Everything here changes files on the server. None of it may leave the only
// copy of something deleted or hidden when a step fails.

// print is how a version of a server file is recognised: size, time, and a
// checksum where reading it is cheap. The time is included even when the
// server can't store ours: the one it reports still changes with the file.
// (Drives are opened with rclone's use_server_modtime, so remotes where our
// own time is slow to read answer from the listing instead of dropping it.)
func (e *Engine) print(ctx context.Context, o fs.Object) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d,%d", o.Size(), o.ModTime(ctx).UnixNano())
	f := o.Fs()
	if !f.Features().SlowHash {
		if ht := f.Hashes().GetOne(); ht != hash.None {
			if sum, err := o.Hash(ctx, ht); err == nil && sum != "" {
				b.WriteString("," + sum)
			}
		}
	}
	return b.String()
}

// move renames a server file to a name nothing else has.
func (e *Engine) move(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	o, err := operations.Move(ctx, e.c.Fs, nil, remote, src)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return e.c.Fs.NewObject(ctx, remote)
	}
	return o, nil
}

// spare makes a name next to remote, for a file that is briefly set aside.
// It is an ordinary visible name: if the app dies at the wrong moment the
// file is there to be seen.
func spare(remote, why string) string {
	ext := path.Ext(remote)
	if ext == path.Base(remote) {
		ext = ""
	}
	return fmt.Sprintf("%s (%s %s)%s", strings.TrimSuffix(remote, ext), why, random.String(6), ext)
}

// replace moves src to remote in place of old. rclone's own move deletes the
// destination first, so a failed move would leave neither.
func (e *Engine) replace(ctx context.Context, src fs.Object, remote string, old fs.Object) (fs.Object, error) {
	if old == nil {
		return e.move(ctx, src, remote)
	}
	// Once started, see it through even if Windows stops waiting.
	ctx = context.WithoutCancel(ctx)
	oldName := old.Remote()
	aside, err := e.move(ctx, old, spare(oldName, "previous version"))
	if err != nil {
		return nil, err
	}
	moved, err := e.move(ctx, src, remote)
	if err != nil {
		if _, rerr := e.move(ctx, aside, oldName); rerr != nil {
			return nil, fmt.Errorf("%w; the old version is on the server as %q", err, aside.Remote())
		}
		return nil, err
	}
	if err := operations.DeleteFile(ctx, aside); err != nil {
		e.c.Logf("the previous version of %q is still on the server as %q: %v", remote, aside.Remote(), err)
	}
	return moved, nil
}

// renameCase changes only the capitals of a name, in two steps for servers
// that think both names are the same file.
func (e *Engine) renameCase(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	ctx = context.WithoutCancel(ctx)
	oldName := src.Remote()
	tmp, err := e.move(ctx, src, spare(remote, "renaming"))
	if err != nil {
		return nil, err
	}
	moved, err := e.move(ctx, tmp, remote)
	if err != nil {
		if _, rerr := e.move(ctx, tmp, oldName); rerr != nil {
			return nil, fmt.Errorf("%w; the file is on the server as %q", err, tmp.Remote())
		}
		return nil, err
	}
	return moved, nil
}

// errRewritten: the server holds something other than what was sent.
var errRewritten = errors.New("the server stored something different from what was sent (some services change files they receive); this PC's copy is kept")

// send uploads in to target, replacing existing if given. It reports whether
// the result matches what was sent, and never deletes anything: rclone's
// upload helper removes the destination when the check fails, which for an
// overwrite is the user's file.
func (e *Engine) send(ctx context.Context, in io.Reader, target string, src Source, existing fs.Object) (obj fs.Object, matches bool, err error) {
	tr := accounting.Stats(ctx).NewTransferRemoteSize(target, src.Size, nil, e.c.Fs)
	defer func() { tr.Done(ctx, err) }()

	ht := e.c.Fs.Hashes().GetOne()
	var sums *hash.MultiHasher
	var options []fs.OpenOption
	if ht != hash.None {
		set := hash.NewHashSet(ht)
		if sums, err = hash.NewMultiHasherTypes(set); err != nil {
			return nil, false, err
		}
		in = io.TeeReader(in, sums)
		options = append(options, &fs.HashesOption{Hashes: set})
	}
	body := tr.Account(ctx, io.NopCloser(in))
	info := object.NewStaticObjectInfo(target, src.ModTime, src.Size, true, nil, e.c.Fs)
	if existing != nil {
		err = existing.Update(ctx, body, info, options...)
		obj = existing
	} else {
		obj, err = e.c.Fs.Put(ctx, body, info, options...)
	}
	if err != nil {
		return nil, false, err
	}
	if obj == nil {
		return nil, false, errors.New("the server didn't confirm the upload")
	}
	matches = obj.Size() < 0 || obj.Size() == src.Size
	if matches && sums != nil {
		want, werr := sums.SumString(ht, false)
		got, gerr := obj.Hash(ctx, ht)
		matches = werr != nil || gerr != nil || got == "" || want == got
	}
	return obj, matches, nil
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
	if e.wasRejected(rel, src.Stamp) {
		return errRewritten // sending the same bytes again changes nothing
	}

	var old fs.Object
	if existing != nil {
		old = existing.obj
	}
	// Where a half-sent file would be visible, send it under a temporary
	// name so an interrupted upload can't damage the old copy.
	feats := e.c.Fs.Features()
	viaTemp := feats.PartialUploads && feats.Move != nil

	var obj fs.Object
	var matches bool
	if viaTemp {
		target := remote + "." + random.String(6) + partSuffix
		obj, matches, err = e.send(ctx, src, target, src, nil)
		if err == nil && !matches {
			err = errors.New("the upload arrived damaged")
		}
		if err == nil {
			obj, err = e.replace(ctx, obj, remote, old)
		}
		if err != nil {
			// Only ever the temporary file.
			if tmp, terr := e.c.Fs.NewObject(context.WithoutCancel(ctx), target); terr == nil {
				_ = tmp.Remove(context.WithoutCancel(ctx))
			}
			return err
		}
	} else {
		obj, matches, err = e.send(ctx, src, remote, src, old)
		if err != nil {
			return err
		}
	}
	e.gen.Add(1)
	// The record is what the server now has, even if the file changed again
	// here: otherwise the next upload would look like a conflict.
	e.c.Store.Put(rel, Record{Print: e.print(ctx, obj)})
	if err := e.c.Store.Save(); err != nil {
		return err
	}
	if !matches {
		// Not marked synced, so nothing here is replaced or released.
		e.reject(rel, src.Stamp)
		return errRewritten
	}
	stamp := src.Stamp
	closeSrc()
	return e.c.Local.Commit(rel, stamp)
}
