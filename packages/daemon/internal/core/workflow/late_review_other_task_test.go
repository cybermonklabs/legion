package workflow_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// lateReviewState gives task "a" one attesting testing step, waiting for attestation, on a line that
// gives the reviewer no place; task "b" has a reviewer step at the same place number, its reviewer
// run under claim "c", and, where withOtherRow, b's reviewer row requesting changes at head "h".
// doc.go rule 14b: a late review is judged on "the reviewer's run of T's place" and "row is of that
// place": T's run and T's row, not another task's.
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

// The reviewer's pass on task "a" at head "h", of its entry 1.
func passOnA() workflow.Report {
	return workflow.Report{Key: "k", Claim: "c", Role: workflow.Reviewer, Task: "a",
		Generation: 1, Serving: 1, Entry: 1, Commit: "h", Verdict: workflow.VerdictPass}
}

// Another task's reviewer row must not change how a report on task "a" is judged: rule 14b reads
// T's run and T's row only. a's line gives the reviewer no place, so rule 9a refuses the report
// before rule 14b is read, with b's row and without it alike; rule 14b's own reading of T's run and
// row is the copy's CaseRules.lateReviewReport_rule, and Faults/LateReviewAnyTask.refutes_rule
// refutes a reading of any task's.
func TestReportOnATaskIsNotJudgedByAnotherTasksReviewerRow(t *testing.T) {
	withRow, withRowEffects := workflow.Step(lateReviewState(true), workflow.NewReport(1, passOnA()))
	without, withoutEffects := workflow.Step(lateReviewState(false), workflow.NewReport(1, passOnA()))
	if !reflect.DeepEqual(withRow.Tasks[0], without.Tasks[0]) || len(withRowEffects) != len(withoutEffects) {
		t.Fatalf("task b's reviewer row changed the judgment of a report on task a:\n with b's row: a = %+v, effects = %+v\n without it:   a = %+v, effects = %+v",
			withRow.Tasks[0], withRowEffects, without.Tasks[0], withoutEffects)
	}
}
