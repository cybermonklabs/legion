package mergewindow

import (
	"slices"
	"testing"
	"time"
)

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
