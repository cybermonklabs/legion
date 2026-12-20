package workflow_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// approvedReviewState is an attesting plan where task "a" passed at h1 and task "d" reviews it, its
// reviewer's row approved at h2. doc.go rule 14c: FAILED_TASKS_NEED_REJECTION refuses an approval
// whose report fails an input where GitHub decides the step: failed holds whether r.FailedTasks named
// it or a fail verdict implied it, and a reviewer's verdict counts only where its task's own work is
// on main (verdictOf), which a's reviewer d's is not.
func approvedReviewState() workflow.State {
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", MergeState: "clean"},
		Tasks: []workflow.Task{
			{ID: "a", At: 1, State: workflow.TaskPassed, PassedHead: "h1",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true}}},
			{ID: "d", At: 1, State: workflow.TaskRunning, Needs: []string{"a"},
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

// An approved review whose report names its one input failed is refused: the approval and the
// report disagree, and GitHub still decides d's round.
func TestApprovedReviewNamingItsInputFailedIsRefused(t *testing.T) {
	report := reviewerReportAt("h1")
	report.FailedTasks = []string{"a"}
	_, effects := workflow.Step(approvedReviewState(), workflow.NewReport(200, report))
	codes := refusalCodes(effects)
	if len(codes) != 1 || codes[0] != "FAILED_TASKS_NEED_REJECTION" {
		t.Fatalf("failed tasks named under an approval: refusals = %v; want one FAILED_TASKS_NEED_REJECTION; effects = %+v",
			codes, effects)
	}
}

// An approved review whose report carries a fail verdict and names no failed task is taken as one with
// no verdict: d's own work is not on main, so its reviewer's verdict gives the step nothing yet
// (LEGION, 2026-12-20 12:42:04Z; INFRA-3570 plan task p-mc-review-pass widens the read). Before that
// ruling a reviewer could send no verdict (api's VERDICT_ROLE_FORBIDDEN) and this core refused one
// under an approval; the fault it catches is that refusal kept.
func TestApprovedReviewWithAFailVerdictIsTakenAsWithNone(t *testing.T) {
	report := reviewerReportAt("h1")
	report.Verdict = workflow.VerdictFail
	_, effects := workflow.Step(approvedReviewState(), workflow.NewReport(200, report))
	_, none := workflow.Step(approvedReviewState(), workflow.NewReport(200, reviewerReportAt("h1")))
	if codes := refusalCodes(effects); len(codes) != 0 {
		t.Fatalf("a fail verdict under an approval: refusals = %v, want none; effects = %+v", codes, effects)
	}
	if got, want := reportEffectKinds(effects), reportEffectKinds(none); !slices.Equal(got, want) {
		t.Fatalf("a fail verdict under an approval answered %v, want %v as with no verdict", got, want)
	}
}

func reportEffectKinds(effects []workflow.Effect) []workflow.EffectKind {
	var kinds []workflow.EffectKind
	for _, effect := range effects {
		kinds = append(kinds, effect.Kind)
	}
	return kinds
}

// The control of TestApprovedReviewNamingItsInputFailedIsRefused: the same report naming no failed
// task fails no input, so it is not refused for that reason, and that check can fail for the reason
// it names.
func TestApprovedReviewWithoutAFailVerdictIsNotRefusedForIt(t *testing.T) {
	_, effects := workflow.Step(approvedReviewState(), workflow.NewReport(200, reviewerReportAt("h1")))
	for _, code := range refusalCodes(effects) {
		if code == "FAILED_TASKS_NEED_REJECTION" {
			t.Fatalf("control: the report without a fail verdict was refused FAILED_TASKS_NEED_REJECTION; effects = %+v",
				effects)
		}
	}
}
