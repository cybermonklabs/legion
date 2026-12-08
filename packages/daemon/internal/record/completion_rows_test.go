package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// In a plan of several tasks a role's newest run can be another task's: here the run of task c's
// reviewer-2, entered at 5 after the run of task a's reviewer at 3. A completion of task a's
// reviewer whose entry no run of task a stands on, one of no entry, one a later run of its step
// raised past, or one task c's run stands on, is read on task a's row, never on task c's, whose
// claim, record and verdict the handoff would overwrite. Its controls are CompletionRow's
// `RoleRowNow(ofTask, taskRuns, …)` read over every task's runs, under which the first two
// completions are read on task c's row, and its task filter of the runs left out, under which the
// third is.
func TestACompletionOfOneTaskIsReadOnARowOfThatTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	own, err := claim.NewToken("legion", issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", issue, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	ofA := PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: own, StepTask: "a", StepPlace: 2}
	ofC := PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: second, StepTask: "c", StepPlace: 2}
	runs := []Run{
		{Ref: StepRef{task: TaskID{issue: issue, generation: 1, id: "a"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Entry: RunEntry{Entry: 3}},
		{Ref: StepRef{task: TaskID{issue: issue, generation: 1, id: "c"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Entry: RunEntry{Entry: 5}},
	}
	for _, tc := range []struct {
		name  string
		entry int64
	}{
		{"a completion of no entry", 0},
		{"a completion of an entry a later run of its step raised past", 2},
		{"a completion of an entry another task's run stands on", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CompletionRow([]PhaseRow{ofA, ofC}, runs, issue, 1, claim.RoleReviewer, tc.entry, "a")
			if got.StepTask != "a" || got.StepPlace != 2 || got.Claim != own {
				t.Fatalf("task a's reviewer's completion of entry %d is read on the row of task %q at place %d, claim %q; want task a's row at place 2, claim %q",
					tc.entry, got.StepTask, got.StepPlace, got.Claim, own)
			}
		})
	}
}

// A role the task gives no place is read among that task's rows too: task b names no reviewer,
// and the reviewer's one row and run are task c's, so a completion of task b's reviewer is read on
// the zero row of no step, never on task c's row now. Its control is CompletionRow read over every
// task's rows and runs, under which the completion is read on task c's row.
func TestARoleATaskGivesNoPlaceIsReadOnNoOtherTasksRow(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	second, err := claim.AgentToken("legion", issue, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	ofC := PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: second, StepTask: "c", StepPlace: 2}
	runs := []Run{{Ref: StepRef{task: TaskID{issue: issue, generation: 1, id: "c"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Entry: RunEntry{Entry: 5}}}
	got := CompletionRow([]PhaseRow{ofC}, runs, issue, 1, claim.RoleReviewer, 0, "b")
	if got.StepTask != "" || got.StepPlace != 0 || got.Claim != "" {
		t.Fatalf("task b's reviewer's completion is read on the row of task %q at place %d, claim %q; want the zero row of no step",
			got.StepTask, got.StepPlace, got.Claim)
	}
}
