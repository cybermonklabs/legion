package accesslog

import (
	"testing"
	"time"
)

func TestTheFirstWaitEndsWithTheFirstConnection(t *testing.T) {
	t.Parallel()
	type wait struct {
		began, ended time.Duration
		connected    bool
	}
	for _, row := range []struct {
		name  string
		waits []wait
		want  time.Duration
	}{
		{"one wait", []wait{{0, 30 * time.Millisecond, true}}, 30 * time.Millisecond},
		{"a later wait of a request that has started", []wait{{0, 5 * time.Millisecond, true}, {10 * time.Millisecond, 3 * time.Second, true}}, 5 * time.Millisecond},
		{"a sibling that waits on", []wait{{100 * time.Millisecond, 800 * time.Millisecond, true}, {0, 2 * time.Second, true}}, 800 * time.Millisecond},
		{"no connection", []wait{{0, 4 * time.Second, false}}, 4 * time.Second},
		{"a read given up, then a connection at once", []wait{{0, time.Second, false}, {5 * time.Second, 5*time.Second + time.Millisecond, true}}, time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var timing Timing
			at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
			for _, w := range row.waits {
				timing.EndFirstWait(at.Add(w.began), at.Add(w.ended), w.connected)
			}
			if got := time.Duration(timing.firstWait.Load()); got != row.want {
				t.Errorf("the first wait is %v, want %v", got, row.want)
			}
		})
	}
}
