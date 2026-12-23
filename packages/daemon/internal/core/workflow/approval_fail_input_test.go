package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// approvedReviewState is an attesting plan where task "a" passed at h1 and task "d" reviews it, its
// reviewer's row approved at h2. doc.go rule 14c: FAILED_TASKS_NEED_REJECTION refuses an approval
// whose report fails an input, where failed holds whether r.FailedTasks named it or a fail verdict
// implied it.
func approvedReviewState() workflow.State {
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", MergeState: "clean"},
		Tasks: []workflow.Task{
			{ID: "a", At: 1, State: workflow.TaskPassed, PassedHead: "h1",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true}}},
			{ID: "d", At: 1, State: workflow.TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"},
				Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "v", Attests: true}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "d", Place: 1, Role: workflow.Reviewer, Claim: "v", Entry: 1, Given: true},
		},
		Rows: []workflow.Row{
			{Task: "d", Place: 1, Role: workflow.Reviewer,
				Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}},
		},
	}
}

// reviewerReportAt is the reviewer's report of its own run, at the head given.
func reviewerReportAt(head string) workflow.Report {
	return workflow.Report{
		Key: workflow.Reviewer + "-1", Claim: "v", Role: workflow.Reviewer, Task: "d",
		Generation: 3, Serving: 3, Entry: 1, Commit: head, Body: "{}",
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

// An approved review whose report carries a fail verdict fails its one input, although it names no
// failed task, so the approval is refused.
func TestApprovedReviewFailingItsInputIsRefused(t *testing.T) {
	report := reviewerReportAt("h1")
	report.Verdict = workflow.VerdictFail
	if len(report.FailedTasks) != 0 {
		t.Fatalf("setup: the report must name no failed task, got %v", report.FailedTasks)
	}
	_, effects := workflow.Step(approvedReviewState(), workflow.NewReport(200, report))
	codes := refusalCodes(effects)
	if len(codes) != 1 || codes[0] != "FAILED_TASKS_NEED_REJECTION" {
		t.Fatalf("fail verdict under an approval: refusals = %v; want one FAILED_TASKS_NEED_REJECTION; effects = %+v",
			codes, effects)
	}
}

// The control: the same report without the fail verdict fails no input, so it is not refused for
// that reason, and the check above can fail for the reason it names.
func TestApprovedReviewWithoutAFailVerdictIsNotRefusedForIt(t *testing.T) {
	_, effects := workflow.Step(approvedReviewState(), workflow.NewReport(200, reviewerReportAt("h1")))
	for _, code := range refusalCodes(effects) {
		if code == "FAILED_TASKS_NEED_REJECTION" {
			t.Fatalf("control: the report without a fail verdict was refused FAILED_TASKS_NEED_REJECTION; effects = %+v",
				effects)
		}
	}
}
