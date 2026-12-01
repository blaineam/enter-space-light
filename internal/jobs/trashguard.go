package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/walk"

	"github.com/blaineam/enter-space-light/internal/settings"
)

// A drive keeps deleted files in a hidden folder on its server, which every
// job leaves alone by excluding it. "delete_excluded" deletes excluded files
// at the destination, and rclone can't protect any from it, so a job with it
// doesn't run where that would destroy deleted files.

const trashDir = ".enterspace/trash"

func deletesExcluded(j settings.Job) bool {
	for k, v := range j.Options {
		if strings.EqualFold(strings.ReplaceAll(strings.TrimLeft(k, "-"), "-", "_"), "delete_excluded") {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "false", "0":
			default:
				return true
			}
		}
	}
	return false
}

// within reports whether the remote inner is outer or inside it.
func within(inner, outer string) bool {
	if !strings.HasSuffix(outer, ":") {
		outer = strings.TrimRight(outer, `/\`)
	}
	rest, ok := strings.CutPrefix(inner, outer)
	return ok && (rest == "" || strings.HasSuffix(outer, ":") || rest[0] == '/' || rest[0] == '\\')
}

func under(root, sub string) string {
	if strings.HasSuffix(root, ":") || strings.HasSuffix(root, "/") {
		return root + sub
	}
	return root + "/" + sub
}

var errFound = errors.New("found")

// holdsFiles reports whether any file is at remote. Not knowing is an error.
func holdsFiles(ctx context.Context, remote string) (bool, error) {
	f, err := fs.NewFs(ctx, remote)
	if errors.Is(err, fs.ErrorIsFile) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	err = walk.ListR(ctx, f, "", true, -1, walk.ListObjects, func(entries fs.DirEntries) error {
		if len(entries) > 0 {
			return errFound
		}
		return nil
	})
	switch {
	case errors.Is(err, errFound):
		return true, nil
	case errors.Is(err, fs.ErrorDirNotFound):
		return false, nil
	}
	return false, err
}

// guardTrash refuses a run that would destroy deleted files kept at dest, or
// kept by a drive of ours somewhere inside it.
func guardTrash(ctx context.Context, j settings.Job, dest string, drives []string) error {
	if !deletesExcluded(j) {
		return nil
	}
	places := []string{dest}
	for _, d := range drives {
		if d != dest && within(d, dest) {
			places = append(places, d)
		}
	}
	for _, p := range places {
		found, err := holdsFiles(ctx, under(p, trashDir))
		if err != nil {
			return fmt.Errorf("couldn't check %s for deleted files (%w), so nothing was run", p, err)
		}
		if found {
			return fmt.Errorf("%s keeps deleted files, which “delete_excluded” would destroy. Remove that option from this sync, or empty the drive's Deleted files first", p)
		}
	}
	return nil
}
