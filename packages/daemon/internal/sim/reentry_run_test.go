package sim

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The reader applied a leave at 09:30, then could not decide whether the 09:45 todo opened the
// next run. The undecided re-entry is incomplete input: the leave must not settle the issue as
// out of the workflow from then on.
func TestAnUndecidedReentryAfterARecordedLeaveRefusesTheRun(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Status = append(root.Status, window.StatusAt{At: at(t, "09:30"), Status: "backlog"},
		window.StatusAt{At: at(t, "09:45"), Status: "todo"})
	root.Timeline.Leaves = []window.Leave{{At: at(t, "09:30"), Status: "backlog", Source: "dispatch"}}
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:45"), Generation: 1,
		State: window.WorkflowUnknown, Field: window.WorkflowReentryField}}
	valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
	_, err := Run(fixtureWindow(t, 2, root, valid), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Slowdown: 2})
	if err == nil || !strings.Contains(err.Error(), window.WorkflowReentryField) {
		t.Errorf("an undecided re-entry after a recorded leave read as settled: %v", err)
	}
}
