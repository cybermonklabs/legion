package workflow_test

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
)

func lateReviewState(withOtherRow bool) workflow.State {
	s := workflow.State{
		Issue: "LEG-7", Generation: 1, Attests: true,
		Tasks: []workflow.Task{
			{ID: "a", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation,
				Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Attests: true}}},
			{ID: "b", At: 1, State: workflow.TaskRunning,
				Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer}}},
		},
		Runs: []workflow.Run{
			{Task: "b", Place: 1, Role: workflow.Reviewer, Claim: "c", Entry: 1, Given: true, Phase: workflow.Testing},
		},
	}
	if withOtherRow {
		s.Rows = []workflow.Row{{Task: "b", Place: 1, Role: workflow.Reviewer,
			Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "h"}}}
	}
	return s
}

func passOnA() workflow.Report {
	return workflow.Report{Key: "k", Claim: "c", Role: workflow.Reviewer, Task: "a",
		Generation: 1, Serving: 1, Entry: 1, Commit: "h", Verdict: workflow.VerdictPass}
}

func TestReportOnATaskIsNotJudgedByAnotherTasksReviewerRow(t *testing.T) {
	withRow, withRowEffects := workflow.Step(lateReviewState(true), workflow.NewReport(1, passOnA()))
	without, withoutEffects := workflow.Step(lateReviewState(false), workflow.NewReport(1, passOnA()))
	if !reflect.DeepEqual(withRow.Tasks[0], without.Tasks[0]) || len(withRowEffects) != len(withoutEffects) {
		t.Fatalf("task b's reviewer row changed the judgment of a report on task a:\n with b's row: a = %+v, effects = %+v\n without it:   a = %+v, effects = %+v",
			withRow.Tasks[0], withRowEffects, without.Tasks[0], withoutEffects)
	}
}
