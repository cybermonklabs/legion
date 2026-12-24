package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTheCloseReadOfAnA2IssueReadsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mode  string
		reads int64
	}{
		{"an A2 issue with an open production check", dispatch.ModeA2, 0},
		{"control: an A1 issue with an open production check", dispatch.ModeA1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := &closeReadLeftClock{now: closeReadLeftStart}
			r := newCloseReadLeftRig(t, clock.Now)
			issue := r.waiting(closeReadLeftIssue)
			issue.Phase, issue.Status, issue.NextChange, issue.NextChanges = phase.Done, "backlog", 3, 1
			issue.CloseWaitSince, issue.CloseWait = nil, nil
			issue.Engine = dispatch.EngineState{RunEpoch: 1, Mode: tc.mode, ModeEpoch: 1}
			r.seed(issue)
			putProductionCheck(t, r.pool, r.records, openCheck(issue, "a1b2c3d4"))
			r.queue(closeReadLeftIssue, clock.Now())
			r.run()
			unused := slices.DeleteFunc(r.logged("outbox close read ended", closeReadLeftIssue), func(line map[string]any) bool {
				return line["outcome"] != "unused"
			})
			if reads := r.reads.Load(); reads != tc.reads || tc.reads == 0 && len(unused) != 1 {
				t.Fatalf("Dispatch was asked the results %d times with unused end lines %v, want %d reads\n%s", reads, unused, tc.reads, r.logs.String())
			}
		})
	}
}
