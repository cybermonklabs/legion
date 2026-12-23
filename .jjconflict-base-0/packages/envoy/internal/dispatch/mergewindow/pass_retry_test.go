package mergewindow

import (
	"slices"
	"testing"
	"time"
)

// TestAFailedPassRetryKeepsItsSchedule reads the wait finishPass sets after a pass that did not
// complete (passRetryAfter), for 0 to 8 failed passes of the same input before it, 8 being the most
// merge_window_passes.failures holds: 5 s doubling to a minute, which it then holds. So a change of
// its first wait or its longest, or the two swapped, fails it.
func TestAFailedPassRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second,
		time.Minute, time.Minute, time.Minute, time.Minute, time.Minute}
	got := make([]time.Duration, len(want))
	for failures := range got {
		got[failures] = passRetryAfter(failures)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the waits after 0 to 8 failed passes are %v, want %v", got, want)
	}
}
