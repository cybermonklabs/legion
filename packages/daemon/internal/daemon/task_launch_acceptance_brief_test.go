package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// TestTheAcceptanceBriefNamesBothCurrentPassReports gives the default acceptance its two needs, the
// current test and review attempts, each after an earlier failed attempt of its task. A need is an
// input that attests nothing, and the brief still names each current pass report by its receipt and
// attempt, and names neither earlier failure.
func TestTheAcceptanceBriefNamesBothCurrentPassReports(t *testing.T) {
	t.Parallel()
	const head, failed = "3c2b1a0f9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b", "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c"
	check := func(task, run, previous, receipt, commit, summary string, launch uint64) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: run, TaskKey: task, Previous: previous, Definition: dispatch.WorkflowTask{ID: task, Role: task},
			Report: &report.Receipt{ID: receipt, Issue: custodyTestIssue, Run: run, Launch: launch, Status: report.Accepted,
				Facts: report.Facts{Commit: commit, Summary: summary}}}
	}
	acceptance := dispatch.WorkflowAttempt{ID: "acceptance-attempt-1", TaskKey: "acceptance",
		Definition: dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Agent: "owner"},
		Inputs:     []dispatch.WorkflowInput{{Attempt: "tester-attempt-2"}, {Attempt: "reviewer-attempt-2"}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{acceptance,
		check("tester", "tester-attempt-1", "", "tester-receipt-1", failed, "The test failed.", 1),
		check("tester", "tester-attempt-2", "tester-attempt-1", "tester-receipt-2", head, "The test passed.", 2),
		check("reviewer", "reviewer-attempt-1", "", "reviewer-receipt-1", failed, "The review failed.", 1),
		check("reviewer", "reviewer-attempt-2", "reviewer-attempt-1", "reviewer-receipt-2", head, "The review passed.", 3),
	}}
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: custodyTestIssue, Task: "acceptance", Attempt: acceptance.ID, Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run", BindingID: "acceptance-binding"}}
	text, err := renderTaskLaunchBrief(snapshot, acceptance, launch, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute,
		Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets", Revision: head}}, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	briefParagraphWith(t, text, "The test passed.", "tester-receipt-2", "tester-attempt-2", head)
	briefParagraphWith(t, text, "The review passed.", "reviewer-receipt-2", "reviewer-attempt-2", head)
	for _, earlier := range []string{"tester-receipt-1", "tester-attempt-1", "reviewer-receipt-1", "reviewer-attempt-1", failed} {
		if strings.Contains(text, earlier) {
			t.Errorf("the acceptance brief names %s, an earlier failed check:\n%s", earlier, text)
		}
	}
}
