//go:build intake_memory_proof

package bus

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type storedKeysWalk func(context.Context, string, uint64, func(int) (subjectsPage, error), func(string) error) error

const ProofStoredKeysPageCapacity = 256

// ProofStoredKeysPage describes one listing request and the caller's work on
// its answer before the next request, or before the walk returned. No page,
// subject, key or response buffer survives in this observation.
type ProofStoredKeysPage struct {
	Keys                             string
	Requested, Answered, VisitsEnded time.Time
	Offset, Total, Subjects          int
	Error                            string
}

// ProofStoredKeysPages is a bounded tail plus the count of all page summaries
// completed since the last reset. Absolute timestamps identify pages crossing
// a reset. Overwritten details never stand silently for the whole listing.
type ProofStoredKeysPages struct {
	Pages             []ProofStoredKeysPage
	Recorded, Dropped uint64
}

// ProofStoredKeysPageRing retains the latest fixed number of page summaries.
// ReadAndReset returns them in completion order and clears their references.
type ProofStoredKeysPageRing struct {
	mu       sync.Mutex
	pages    [ProofStoredKeysPageCapacity]ProofStoredKeysPage
	recorded uint64
}

func (r *ProofStoredKeysPageRing) Record(page ProofStoredKeysPage) {
	// Only the two fixed route filters are observed. Error text is capped and
	// copied so even a short slice cannot retain an arbitrary error buffer.
	switch page.Keys {
	case "github.>":
		page.Keys = "github.>"
	case "slack.>":
		page.Keys = "slack.>"
	default:
		return
	}
	page.Error = strings.Clone(page.Error[:min(len(page.Error), 256)])
	r.mu.Lock()
	r.pages[r.recorded%ProofStoredKeysPageCapacity] = page
	r.recorded++
	r.mu.Unlock()
}

func (r *ProofStoredKeysPageRing) ReadAndReset() ProofStoredKeysPages {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := min(r.recorded, uint64(ProofStoredKeysPageCapacity))
	out := ProofStoredKeysPages{Pages: make([]ProofStoredKeysPage, int(n)), Recorded: r.recorded, Dropped: r.recorded - n}
	for i := range out.Pages {
		out.Pages[i] = r.pages[(r.recorded-n+uint64(i))%ProofStoredKeysPageCapacity]
	}
	clear(r.pages[:])
	r.recorded = 0
	return out
}

type proofStoredKeysObserver struct {
	ring *ProofStoredKeysPageRing
	hook func(keys, point string, at time.Time)
}

var proofStoredKeysPages atomic.Pointer[proofStoredKeysObserver]

// ObserveStoredKeysPagesForProof observes only the held bucket's route walks.
// The hook receives request and answer boundaries synchronously, so a bounded
// read meter can integrate their overlap without retaining a read-event log.
// Restore only after every observed walk has joined.
func ObserveStoredKeysPagesForProof(ring *ProofStoredKeysPageRing, hook func(keys, point string, at time.Time)) func() {
	previous := proofStoredKeysPages.Swap(&proofStoredKeysObserver{ring: ring, hook: hook})
	return func() { proofStoredKeysPages.Store(previous) }
}

func observeStoredKeysPage(keys string, walk storedKeysWalk) storedKeysWalk {
	observer := proofStoredKeysPages.Load()
	if observer == nil || (keys != "github.>" && keys != "slack.>") {
		return walk
	}
	return func(ctx context.Context, prefix string, through uint64, read func(int) (subjectsPage, error), visit func(string) error) error {
		if prefix != subjectsPrefix(IntakeHeldBucket) {
			return walk(ctx, prefix, through, read, visit)
		}
		var previous ProofStoredKeysPage
		var havePrevious bool
		finish := func(at time.Time) {
			if havePrevious {
				previous.VisitsEnded = at
				observer.ring.Record(previous)
				havePrevious = false
			}
		}
		defer func() { finish(time.Now()) }()
		return walk(ctx, prefix, through, func(offset int) (subjectsPage, error) {
			finish(time.Now())
			requested := time.Now()
			if observer.hook != nil {
				observer.hook(keys, "request", requested)
			}
			page, err := read(offset)
			answered := time.Now()
			if observer.hook != nil {
				observer.hook(keys, "answer", answered)
			}
			previous = ProofStoredKeysPage{Keys: keys, Requested: requested, Answered: answered, Offset: offset, Total: page.Total, Subjects: len(page.subjects)}
			if err != nil {
				previous.Error = err.Error()
			}
			havePrevious = true
			return page, err
		}, visit)
	}
}
