package daemon

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	clocks "github.com/sjawhar/envoy/clock"
)

// retainedRelist reads again the issues whose retained listings admission dropped (admit.UseRetainedListingDrop), one
// wait of owedPassBackoffCap after the drop. Each read is the issue reconcile of that issue (wakeIssueReconcile), the
// listing that queues a retained listing again where the record still differs from Dispatch. Without it a dropped
// listing waited for the next listing of its issue: a Dispatch gap, a failed read's retry or a boot. A listing that keeps
// failing costs one read of its issue and retainedListingTries owed passes per wait; a drop while a read is pending
// joins that read and moves no deadline (INFRA-9179).
type retainedRelist struct {
	clock owedPassClock
	after time.Duration

	mu    sync.Mutex
	due   time.Time
	keys  map[string]bool
	moved chan struct{}
}

const retainedRelistLine = "admission: the issues of dropped retained listings are listed again"

func newRetainedRelist() *retainedRelist {
	return &retainedRelist{clock: clocks.Real(), after: owedPassBackoffCap, moved: make(chan struct{}, 1)}
}

func (r *retainedRelist) dropped(keys []string) {
	r.mu.Lock()
	if r.keys == nil {
		r.keys = make(map[string]bool)
	}
	for _, key := range keys {
		r.keys[key] = true
	}
	if r.due.IsZero() {
		r.due = r.clock.Now().Add(r.after)
	}
	r.mu.Unlock()
	select {
	case r.moved <- struct{}{}:
	default:
	}
}

func (r *retainedRelist) next() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.due
}

// take answers the keys to read once their deadline has passed at now, and clears them.
func (r *retainedRelist) take(now time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.due.IsZero() || now.Before(r.due) {
		return nil
	}
	keys := slices.Sorted(maps.Keys(r.keys))
	r.due, r.keys = time.Time{}, nil
	return keys
}

func (w *workflowRuntime) relistDroppedListings(ctx context.Context) {
	r := w.retainedRelist
	if r == nil {
		return
	}
	timer := r.clock.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var armed time.Time
	for {
		if next := r.next(); !next.Equal(armed) {
			armed = next
			timer.Stop()
			if !armed.IsZero() {
				timer.Reset(armed.Sub(r.clock.Now()))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-r.moved:
		case <-timer.C():
			armed = time.Time{}
			keys := r.take(r.clock.Now())
			if len(keys) == 0 {
				continue
			}
			w.log.Info(retainedRelistLine, "issues", keys, "after", r.after)
			for _, key := range keys {
				w.wakeIssueReconcile(key)
			}
		}
	}
}
