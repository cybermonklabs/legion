package clock_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestAnOffsetClockMovesItsNowAndArmsEachMomentOnTheClockBelowIt(t *testing.T) {
	start := time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC)
	seed := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	below := clocktest.New(start)
	shifted := clock.Offset(below, seed.Sub(start))
	if now := shifted.Now(); !now.Equal(seed) {
		t.Fatalf("the offset clock's now is %s, want the moment it was moved to, %s", now, seed)
	}
	timer := shifted.NewTimerAt(seed.Add(time.Minute))
	defer timer.Stop()
	if armed := below.Armed(); !slices.Equal(armed, []time.Time{start.Add(time.Minute)}) {
		t.Fatalf("a timer at a minute past the offset clock's now is armed at %v on the clock below, want %s", armed, start.Add(time.Minute))
	}
	timer.ResetAt(seed.Add(3 * time.Minute))
	waited := shifted.NewTimer(time.Minute)
	defer waited.Stop()
	if armed := below.Armed(); !slices.Equal(armed, []time.Time{start.Add(time.Minute), start.Add(3 * time.Minute)}) {
		t.Fatalf("after a reset to 3 minutes past and a wait of a minute, the clock below holds %v, want %s and %s", armed, start.Add(time.Minute), start.Add(3*time.Minute))
	}
	bounded, cancel := shifted.WithDeadline(context.Background(), seed.Add(2*time.Minute))
	defer cancel()
	if err := bounded.Err(); err != nil {
		t.Fatalf("a deadline 2 minutes past the offset clock's now ended before any time passed: %v", err)
	}
	below.Advance(2 * time.Minute)
	if err := bounded.Err(); err == nil {
		t.Fatal("a deadline 2 minutes past the offset clock's now was still open after the clock below ran 2 minutes")
	}
	if now := shifted.Now(); !now.Equal(seed.Add(2 * time.Minute)) {
		t.Fatalf("after the clock below ran 2 minutes the offset clock's now is %s, want %s", now, seed.Add(2*time.Minute))
	}
	if same := clock.Offset(below, 0); same != clock.Clock(below) {
		t.Fatalf("an offset of zero answered %T, want the clock below itself", same)
	}
}
