package cloudfiles

import (
	"testing"
	"time"
)

func TestDeleteRightAfterARefusedMoveIsRefused(t *testing.T) {
	var r refusals
	t0 := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	if r.covers("a.txt", t0) {
		t.Fatal("nothing refused yet")
	}
	r.refused("Photos/2030", t0)
	for _, p := range []string{"Photos/2030", "photos/2030/img.jpg", "Photos/2030/sub/x", "Photos"} {
		if !r.covers(p, t0.Add(time.Second)) {
			t.Errorf("%s must be protected", p)
		}
	}
	for _, p := range []string{"Photos/2031", "Photos/2030 copy", "other.txt"} {
		if r.covers(p, t0.Add(time.Second)) {
			t.Errorf("%s has nothing to do with it", p)
		}
	}
	// Later, deleting it is the person's own choice.
	if r.covers("Photos/2030", t0.Add(fallbackWindow)) {
		t.Fatal("still refused")
	}
}
