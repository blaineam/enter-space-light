package cloudfiles

import (
	"strings"
	"sync"
	"time"
)

// fallbackWindow is how long after refusing a move out of the drive that
// deleting the same item is refused too.
const fallbackWindow = 30 * time.Second

// refusals remembers refused moves. When the move was the Recycle Bin and is
// refused (the content isn't on this PC), Windows can go straight on to delete
// the item for good, without asking. Allowing that delete would turn
// "recycle" into permanent loss.
type refusals struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (r *refusals) refused(rel string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.at == nil {
		r.at = map[string]time.Time{}
	}
	r.at[strings.ToLower(rel)] = now
}

// covers reports whether rel is a recently refused item, is inside one (the
// shell deletes a folder's contents first), or holds one.
func (r *refusals) covers(rel string, now time.Time) bool {
	rel = strings.ToLower(rel)
	r.mu.Lock()
	defer r.mu.Unlock()
	for item, when := range r.at {
		if now.Sub(when) >= fallbackWindow {
			delete(r.at, item)
			continue
		}
		if rel == item || strings.HasPrefix(rel, item+"/") || strings.HasPrefix(item, rel+"/") {
			return true
		}
	}
	return false
}
