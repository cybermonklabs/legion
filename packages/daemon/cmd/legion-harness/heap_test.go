package main

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A process whose local work never goes quiet still returns its heap: a release comes every
// interval while the work continues, and one more after it goes quiet. A process with no work
// releases nothing.
func TestHeapReleaseFollowsWorkThatNeverGoesQuiet(t *testing.T) {
	t.Parallel()
	released := make(chan time.Time, 64)
	h := heapRelease{quiet: 5 * time.Millisecond, interval: 50 * time.Millisecond, release: func() { released <- time.Now() }}
	activity, stop := h.start(t.Context(), slog.New(slog.DiscardHandler))
	defer stop()
	if testwait.Holds(4*h.interval, h.quiet, func() bool { return len(released) > 0 }) {
		t.Fatal("a process with no local work released its heap")
	}
	activity(1)
	// A release is due one interval after the last; twenty leave room for a loaded machine.
	bound := 20 * h.interval
	first := testwait.ReceiveWithin(t, bound, "a release while the work continues", "work that never goes quiet must still release", released)
	second := testwait.ReceiveWithin(t, bound, "a second release while the work continues", "a release is due every interval while work continues", released)
	if gap := second.Sub(first); gap < h.interval {
		t.Fatalf("two releases while the work continued came %s apart, want at least %s", gap, h.interval)
	}
	activity(-1)
	testwait.ReceiveWithin(t, bound, "the release after the work went quiet", "a quiet spell releases", released)
}
