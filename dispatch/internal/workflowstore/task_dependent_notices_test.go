package workflowstore

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// TestADependentHearsOfTheCIFixOnlyWhileItIsCurrent reads the notice that a running dependent of
// the work hears when a failed CI check of the work starts its fix. The notice names the fix as
// active while the fix is current. A release can release the fix in the same write that started
// it (SettleHeldCI), and then the notice names no fix, since the next take runs it.
func TestADependentHearsOfTheCIFixOnlyWhileItIsCurrent(t *testing.T) {
	t.Parallel()
	for _, current := range []bool{true, false} {
		w := &TaskWorkflow{byAttempt: map[string]taskAttemptState{}}
		for i, a := range []TaskAttempt{
			{ID: "work", Task: "work", TaskKey: PlanTask{ID: "work"}.TaskKey(), Report: &report.Receipt{ID: "report-work"}},
			{ID: "fix", Task: "work", TaskKey: PlanTask{ID: "work"}.TaskKey(), Previous: "work", FixCheck: "startup", Current: current},
			{ID: "dependent", Task: "test", TaskKey: PlanTask{ID: "test"}.TaskKey(), Current: true,
				Inputs: []AttemptInput{{Attempt: "work"}}, Launches: []AttemptLaunch{{Number: 1, Session: "session-dependent"}}},
		} {
			w.Attempts = append(w.Attempts, a)
			w.byAttempt[a.ID] = taskAttemptState{index: i}
		}
		before := w.TaskNoticeBasis()
		w.CIFailures = []TaskCIFailure{{Source: "work", Fix: "fix", Repository: "acme/widgets", Head: "head", Check: "startup"}}
		want := ""
		if current {
			want = "fix"
		}
		if notices := w.DependentNotices(before); len(notices) != 1 || notices[0].DependentAttempt != "dependent" || notices[0].Fix != want {
			t.Errorf("with a current fix %t the dependent hears %+v, want one notice that names the fix %q", current, notices, want)
		}
	}
}
