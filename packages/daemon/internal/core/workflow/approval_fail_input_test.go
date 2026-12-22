package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func reviewOfOneInput() workflow.State {
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{Task: "d", State: workflow.PullRequestOpen, Head: "h2", MergeState: "clean"},
		Tasks: []workflow.Task{
			{ID: "a", At: 1, State: workflow.TaskPassed, PassedHead: "h1",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true}}},
			{ID: "d", At: 1, State: workflow.TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"},
				JoinedHead: "h2", PullHead: "h2", JoinedInputs: []workflow.Input{{Key: "a", Head: "h1"}},
				Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "v", Attests: true}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "d", Place: 1, Role: workflow.Reviewer, Claim: "v", Entry: 1, Given: true},
		},
	}
}

func reviewerReportAt(verdict string) workflow.Report {
	return workflow.Report{
		Key: workflow.Reviewer + "-1", Claim: "v", Role: workflow.Reviewer, Task: "d",
		Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Verdict: verdict, Body: "{}",
		Record: "rec", Version: 1, Session: "s",
	}
}

func refusalCodes(effects []workflow.Effect) []string {
	var codes []string
	for _, effect := range effects {
		if effect.Kind == workflow.EffectRefuse {
			codes = append(codes, effect.Refuse.Code)
		}
	}
	return codes
}

func TestApprovedReviewFailingItsInputIsRefused(t *testing.T) {
	t.Parallel()
	report := reviewerReportAt(workflow.VerdictPass)
	report.FailedTasks = []string{"a"}
	got, effects := workflow.Step(reviewOfOneInput(), workflow.NewReport(200, report))
	codes := refusalCodes(effects)
	if len(effects) != 1 || len(codes) != 1 || codes[0] != "FAILED_TASKS_NEED_REJECTION" ||
		got.PullRequest.Approval.Yes || len(got.Rows) != 0 || len(got.Applied) != 0 {
		t.Fatalf("approve naming a failed input: approval=%+v, rows=%+v, effects=%+v; want only FAILED_TASKS_NEED_REJECTION",
			got.PullRequest.Approval, got.Rows, effects)
	}
}

func TestApprovalWithoutFailedInputsAndChangesWithAnImplicitInputAreTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict string
		want    workflow.TaskState
	}{
		{workflow.VerdictPass, workflow.TaskPassed},
		{workflow.VerdictFail, workflow.TaskRunning},
	} {
		got, effects := workflow.Step(reviewOfOneInput(), workflow.NewReport(200, reviewerReportAt(tc.verdict)))
		if codes := refusalCodes(effects); len(codes) != 0 {
			t.Fatalf("%s: refusals=%v; want the completion accepted", tc.verdict, codes)
		}
		if got.Tasks[1].State != tc.want || got.PullRequest.Approval.Yes != (tc.verdict == workflow.VerdictPass) ||
			(tc.verdict == workflow.VerdictFail && (got.Tasks[0].State != workflow.TaskRunning || got.Tasks[1].Wait != workflow.WaitAttestation)) {
			t.Errorf("%s: tasks=%+v, approval=%+v, effects=%+v; want d=%s and a returned only for changes",
				tc.verdict, got.Tasks, got.PullRequest.Approval, effects, tc.want)
		}
	}
}
