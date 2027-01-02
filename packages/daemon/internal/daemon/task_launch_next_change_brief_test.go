package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
)

// TestANextChangesImplementerBriefStartsFromTheEarlierMerge launches the implementer of a next
// change of a task-form issue: an attempt of the issue's earlier plan reported acme/widgets#7,
// which merged into main at its final head. The brief names that merge, and its working-copy
// command carries the merge's base and final head. Where the pull request names no base, the base
// is the issue's recorded default branch. A merged pull request of the current plan, or a
// placement that names a revision, leaves the brief's command as it was.
func TestANextChangesImplementerBriefStartsFromTheEarlierMerge(t *testing.T) {
	t.Parallel()
	const merged, landed, input = "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d", "5e6f708192a3b4c5d6e7f8091a2b3c4d1a2b3c4d", "9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c"
	branch := taskbranch.Of(custodyTestIssue, "implement", 2)
	command := shellprefix.LegionProgram + " working-copy --branch " + shellprefix.Word(branch)
	implementer := dispatch.WorkflowTask{ID: "implement", Role: "implementer"}
	current := dispatch.WorkflowAttempt{ID: "implement-attempt-2", Task: "implement", TaskKey: "default/implement", PlanID: "plan-2", Definition: implementer}
	snapshotOf := func(reportedBy, base string) dispatch.WorkflowSnapshot {
		earlier := dispatch.WorkflowAttempt{ID: "implement-attempt-1", Task: "implement", TaskKey: "default/implement", PlanID: reportedBy, Definition: implementer,
			Report: &report.Receipt{ID: "implement-receipt-1", Issue: custodyTestIssue, Run: "implement-attempt-1", Launch: 1, Status: report.Accepted,
				Facts: report.Facts{Commit: merged, Summary: "The change is done.", PullRequest: &report.ResultPullRequest{Repository: "acme/widgets", Number: 7}}}}
		return dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Plan: &dispatch.WorkflowPlan{ID: "plan-2", Generation: 2},
			Attempts:     []dispatch.WorkflowAttempt{earlier, current},
			PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 7, Head: merged, Merge: landed, State: "merged", Base: base, Protected: true}}}
	}
	brief := func(t *testing.T, snapshot dispatch.WorkflowSnapshot, revision string) string {
		t.Helper()
		placement := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets", Revision: revision}
		chosen, err := taskLaunchChoice(snapshot, current, placement, nil, func() (string, error) { return "trunk", nil })
		if err != nil {
			t.Fatal(err)
		}
		launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: custodyTestIssue, Task: "implement", Attempt: current.ID, Launch: 1},
			TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run", BindingID: "implement-binding"}}
		text, err := renderTaskLaunchBrief(snapshot, current, launch, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &placement},
			taskTextOptions{Branch: &chosen})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	for _, tc := range []struct{ name, base, want string }{
		{name: "the merge names its base", base: "main", want: "main"},
		{name: "the merge names no base", want: "trunk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := brief(t, snapshotOf("plan-1", tc.base), "")
			if want := "`" + command + " --base " + tc.want + " --merged-head " + merged + "`"; !strings.Contains(text, want) {
				t.Fatalf("the next change's brief does not give the command %s, with the earlier merge's base and final head:\n%s", want, text)
			}
			if want := "This change starts from the merge of acme/widgets#7 into `" + tc.want + "`, whose final head is " + merged + "."; !strings.Contains(text, want) {
				t.Errorf("the next change's brief does not name the earlier merge record with %q:\n%s", want, text)
			}
			if want := "If it says that branch " + tc.want + " on origin holds commits that " + branch + " does not hold, merge origin's `" + tc.want + "` into the branch before your first edit."; !strings.Contains(text, want) {
				t.Errorf("the next change's brief does not tell the agent to merge the base that moved on, %q:\n%s", want, text)
			}
			if strings.Contains(text, "--from") {
				t.Errorf("the next change's brief gives --from:\n%s", text)
			}
		})
	}
	for _, tc := range []struct{ name, reportedBy, revision, want string }{
		{name: "a merged pull request of the current plan", reportedBy: "plan-2", want: "`" + command + "`"},
		{name: "a placement that names a revision", reportedBy: "plan-1", revision: input, want: "`" + command + " --from " + input + "`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := brief(t, snapshotOf(tc.reportedBy, "main"), tc.revision)
			if !strings.Contains(text, tc.want) {
				t.Errorf("the brief does not give the command %s:\n%s", tc.want, text)
			}
			if strings.Contains(text, "--merged-head") || strings.Contains(text, "acme/widgets#7") {
				t.Errorf("the brief starts the branch from the merge of acme/widgets#7:\n%s", text)
			}
		})
	}
}
