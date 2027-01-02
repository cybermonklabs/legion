package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskbranch"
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

// TestACheckBriefNamesTheHeadItsReportMustName launches an acceptance in its owner's issue working
// copy, as a live plan does: its placement names no revision, and its one input, the test, passed at
// the pull request's head. Without `report`, the report tool names the commit that working copy
// stands on, the default branch, and Dispatch holds the merge, since each check of a merge must name
// the pull request's head. So the brief tells the acceptance to give `report` with `head` at the
// commit its inputs checked, or at the revision its placement names. Inputs at two commits name no
// commit, and a task that writes work on a branch of its own gets no such line.
func TestACheckBriefNamesTheHeadItsReportMustName(t *testing.T) {
	t.Parallel()
	const head, other = "3c2b1a0f9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b", "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c"
	const asks = "give `report` as JSON text with `head` set to"
	passed := func(task, run, commit string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: run, TaskKey: task, Definition: dispatch.WorkflowTask{ID: task, Role: "tester"},
			Report: &report.Receipt{ID: run + "-receipt", Issue: custodyTestIssue, Run: run, Launch: 1, Status: report.Accepted,
				Facts: report.Facts{Commit: commit, Summary: "The test passed."}}}
	}
	brief := func(t *testing.T, role string, inputs []dispatch.WorkflowAttempt, revision string, options taskTextOptions) string {
		t.Helper()
		task := dispatch.WorkflowAttempt{ID: "check-attempt", TaskKey: "check", Definition: dispatch.WorkflowTask{ID: "check", Role: role, Agent: "owner"}}
		snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue}
		for _, input := range inputs {
			task.Inputs = append(task.Inputs, dispatch.WorkflowInput{Attempt: input.ID})
			snapshot.Attempts = append(snapshot.Attempts, input)
		}
		snapshot.Attempts = append(snapshot.Attempts, task)
		launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: custodyTestIssue, Task: "check", Attempt: task.ID, Launch: 1},
			TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run", BindingID: "check-binding"}}
		text, err := renderTaskLaunchBrief(snapshot, task, launch, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute,
			Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets", Revision: revision}}, options)
		if err != nil {
			t.Fatal(err)
		}
		body, _, _ := strings.Cut(text, "\n\nTask report identity: ")
		return body
	}
	t.Run("the acceptance of a test that passed at the head", func(t *testing.T) {
		body := brief(t, "acceptance", []dispatch.WorkflowAttempt{passed("own-test", "test-attempt", head)}, "", taskTextOptions{})
		if !strings.Contains(body, asks+" "+head) {
			t.Errorf("the acceptance brief does not ask for a report whose head is %s, the commit its input checked:\n%s", head, body)
		}
	})
	t.Run("the placement's revision", func(t *testing.T) {
		body := brief(t, "acceptance", []dispatch.WorkflowAttempt{passed("own-test", "test-attempt", other)}, head, taskTextOptions{})
		if !strings.Contains(body, asks+" "+head) {
			t.Errorf("the acceptance brief does not ask for a report whose head is %s, its placement's revision:\n%s", head, body)
		}
	})
	t.Run("inputs at two commits", func(t *testing.T) {
		body := brief(t, "acceptance", []dispatch.WorkflowAttempt{passed("left-test", "left-attempt", head),
			passed("right-test", "right-attempt", other)}, "", taskTextOptions{})
		if !strings.Contains(body, asks+" the commit you checked") {
			t.Errorf("the brief of a check whose inputs name two commits does not ask for a report with the commit it checked:\n%s", body)
		}
		if strings.Contains(body, asks+" "+head) || strings.Contains(body, asks+" "+other) {
			t.Errorf("the brief of a check whose inputs name two commits names one of them as its head:\n%s", body)
		}
	})
	t.Run("a step task with a branch of its own", func(t *testing.T) {
		body := brief(t, "writer", []dispatch.WorkflowAttempt{passed("own-test", "test-attempt", head)}, "",
			taskTextOptions{Branch: &taskbranch.Choice{Branch: "legion/" + custodyTestIssue + ".own"}})
		if strings.Contains(body, asks) {
			t.Errorf("the brief of a task that writes work on its own branch asks for a checked head:\n%s", body)
		}
	})
}
