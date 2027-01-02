package core

import (
	"testing"
	"time"
)

func TestFirstImplementHoursDoesNotCountMissingEndOfFinishedRun(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	cut := start.Add(5 * time.Hour)
	finished := TaskSignRun{Role: "implement", StartedAt: &start, Result: "passed"}
	if got := firstImplementHours(cut, nil, []TaskSignRun{finished}); got != 0 {
		t.Errorf("finished run without its end counts %.1f hours, want none", got)
	}
	live := TaskSignRun{Role: "implement", StartedAt: &start}
	if got := firstImplementHours(cut, nil, []TaskSignRun{live}); got != 5 {
		t.Errorf("live run without its end counts %.1f hours, want five", got)
	}
}
