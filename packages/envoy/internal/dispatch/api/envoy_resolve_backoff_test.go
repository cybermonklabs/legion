package api

import (
	"slices"
	"testing"
	"time"
)

// TestASendersTakeoverRetryKeepsItsSchedule reads the schedule of a sender's waits between its
// tries at a listener being replaced (takeoverBackoff), by the wait it last used as
// takeoverRetry.again reads it, through its cap twice: 250 ms doubling to 2 s, then 2 s. So a
// wrong base or cap, or the two swapped, fails it.
func TestASendersTakeoverRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	want := []time.Duration{250 * ms, 500 * ms, 1000 * ms, 2000 * ms, 2000 * ms}
	waits := make([]time.Duration, 0, len(want))
	var wait time.Duration
	for range want {
		wait = takeoverBackoff.Next(wait)
		waits = append(waits, wait)
	}
	if !slices.Equal(waits, want) {
		t.Errorf("a sender's tries at a listener being replaced wait %v, want %v", waits, want)
	}
}
