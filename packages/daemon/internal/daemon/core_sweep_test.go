package daemon

import (
	"testing"
	"time"

	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// The workflow core is swept on the entry sweep's tick (tickEntrySweep, sweepCore), so a work point
// waits for its owner notice no longer than that tick's period after it falls due: the period a
// daemon with no override ticks at (entrySweepPeriod) is within the smallest work limit of the
// composed step's default limits (coredaemon.DefaultLimits).
func TestTheEntrySweepsTickSweepsTheCoreWithinTheSmallestWorkLimit(t *testing.T) {
	t.Parallel()
	limits := coredaemon.DefaultLimits()
	smallest := time.Duration(min(limits.WorkStart, limits.WorkDeliver, limits.WorkNotice)) * time.Millisecond
	if got := entrySweepPeriod(0); got <= 0 || got > smallest {
		t.Fatalf("the entry sweep's period with no override = %s, want more than zero and at most the smallest work limit %s: a due work point would wait longer for its sweep",
			got, smallest)
	}
}
