package cloudfiles

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClaimRootProtectsExistingFiles(t *testing.T) {
	state, base := t.TempDir(), t.TempDir()
	mine := filepath.Join(base, "Documents")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "taxes.pdf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := claimRoot(state, mine, "cloud:", "d1"); err == nil {
		t.Fatal("adopted a folder with someone's files in it")
	}
	drive := filepath.Join(base, "Cloud")
	dir, err := claimRoot(state, drive, "cloud:", "d1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(drive, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(drive, "placeholder"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := claimRoot(state, drive, "cloud:", "d1"); err != nil {
		t.Fatal("couldn't reconnect to its own folder:", err)
	}
	if _, err := claimRoot(state, drive, "othercloud:", "d1"); err == nil {
		t.Fatal("another remote took over the folder")
	}
	// Emptied: free for anything, with no old records.
	if err := os.WriteFile(filepath.Join(dir, itemsFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(drive, "placeholder")); err != nil {
		t.Fatal(err)
	}
	if _, err := claimRoot(state, drive, "othercloud:", "d2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, itemsFile)); err == nil {
		t.Fatal("kept stale records")
	}
	if len(owned(state, "d2")) != 1 || len(owned(state, "d1")) != 0 {
		t.Fatal("ownership")
	}
}
