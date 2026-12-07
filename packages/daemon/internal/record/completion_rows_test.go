package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// In a plan of several tasks a role's row with the highest entry can be another task's: here the
// row of task c's reviewer-2, entered at 5 after the row of task a's reviewer at 3. A completion
// of task a's reviewer whose entry no row of task a stands on, one of no entry, one a later run of
// its step raised past, or one task c's row stands on, is read on task a's row, never on task c's,
// whose claim, record and verdict the handoff would overwrite. Its controls are CompletionRow's
// `PhaseRowOf(ofTask, role)` read as `PhaseRowOf(rows, role)`, under which the first two
// completions are read on task c's row, and its `rowOnEntry(ofTask, …)` read as
// `rowOnEntry(rows, …)`, under which the third is.
func TestACompletionOfOneTaskIsReadOnARowOfThatTask(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "LEGION-208", Project: "LEGION", Phase: phase.Implementing}
	own, err := claim.NewToken("legion", issue.Key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", issue.Key, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	ofA := PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: own, StepTask: "a", StepPlace: 2, Entry: 3}
	ofC := PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: second, StepTask: "c", StepPlace: 2, Entry: 5}
	steps := []PlanStep{{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"}}
	at := TaskPlace{Kind: PlaceStep, Position: 1}
	for _, tc := range []struct {
		name  string
		entry int64
	}{
		{"a completion of no entry", 0},
		{"a completion of an entry a later run of its step raised past", 2},
		{"a completion of an entry another task's row stands on", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CompletionRow([]PhaseRow{ofA, ofC}, issue, claim.RoleReviewer, tc.entry, "a", at, steps, true)
			if got.StepTask != "a" || got.StepPlace != 2 || got.Entry != 3 || got.Claim != own {
				t.Fatalf("task a's reviewer's completion of entry %d is read on the row of task %q at place %d, entry %d, claim %q; want task a's row at place 2, entry 3, claim %q",
					tc.entry, got.StepTask, got.StepPlace, got.Entry, got.Claim, own)
			}
		})
	}
}

// A role the task gives no place is read among that task's rows too, whether it works the issue's
// phase or not: task b names no reviewer, and the reviewer's one row is task c's, so a completion
// of task b's reviewer is read on the zero row of no step, never on task c's row now. Its control
// is CompletionRow's two RoleRowAt calls read over every task's rows, under which both completions
// are read on task c's row.
func TestARoleATaskGivesNoPlaceIsReadOnNoOtherTasksRow(t *testing.T) {
	t.Parallel()
	second, err := claim.AgentToken("legion", "LEGION-208", "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	ofC := PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: second, StepTask: "c", StepPlace: 2, Entry: 5}
	steps := []PlanStep{{Task: "b", Position: 1, Role: "implementer"}}
	at := TaskPlace{Kind: PlaceStep, Position: 1}
	for _, tc := range []struct {
		name string
		in   phase.Phase
	}{
		{"the role works the issue's phase", phase.Reviewing},
		{"the role works another phase than the issue's", phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := Issue{Key: "LEGION-208", Project: "LEGION", Phase: tc.in}
			got := CompletionRow([]PhaseRow{ofC}, issue, claim.RoleReviewer, 0, "b", at, steps, false)
			if got.StepTask != "" || got.StepPlace != 0 || got.Entry != 0 || got.Claim != "" {
				t.Fatalf("task b's reviewer's completion in %s is read on the row of task %q at place %d, entry %d, claim %q; want the zero row of no step",
					tc.in, got.StepTask, got.StepPlace, got.Entry, got.Claim)
			}
		})
	}
}

// Entry numbers rise across every row of a role, but a different agent's step does not make this
// worker's served entry another step's. The comparison reads the stored worker through the same
// rule as the step-worker fences, including both spellings of the role's own claim. A completion
// of no entry is behind no other step.
func TestOtherStepsEntryCountsOnlyTheSameWorkersOtherSteps(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "LEGION-208", Project: "LEGION"}
	own, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", issue.Key, "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	current := PhaseRow{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 3, Entry: 4}
	earlier := PhaseRow{Role: claim.RoleImplementer, Claim: own, StepTask: "a", StepPlace: 1, Entry: 2}
	sibling := PhaseRow{Role: claim.RoleImplementer, Claim: second, StepTask: "b", StepPlace: 1, Entry: 100}
	retro := PhaseRow{Role: claim.RoleImplementer, Claim: own, StepTask: "a", StepPlace: 0, Entry: 5}
	anotherTask := PhaseRow{Role: claim.RoleImplementer, Claim: own, StepTask: "c", StepPlace: 1, Entry: 6}
	for _, tc := range []struct {
		name string
		row  PhaseRow
		rows []PhaseRow
		want int64
	}{
		{"no other step", current, []PhaseRow{current}, 0},
		{"the same worker at an earlier step", current, []PhaseRow{current, earlier}, 2},
		{"another agent alone", current, []PhaseRow{current, sibling}, 0},
		{"another agent's higher entry cannot hide this worker's", current, []PhaseRow{current, sibling, earlier}, 2},
		{"the same worker's retro", current, []PhaseRow{current, earlier, retro, sibling}, 5},
		{"the same worker at another task", current, []PhaseRow{current, sibling, anotherTask, retro}, 6},
		{"a numbered worker ignores the role's own claim", sibling, []PhaseRow{sibling, earlier, retro, anotherTask}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OtherStepsEntry(tc.rows, tc.row, issue, tc.row.Entry)
			if err != nil || got != tc.want {
				t.Fatalf("OtherStepsEntry = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
	t.Run("a completion of no entry", func(t *testing.T) {
		if got, err := OtherStepsEntry([]PhaseRow{current, earlier, retro}, current, issue, 0); err != nil || got != 0 {
			t.Fatalf("OtherStepsEntry of entry 0 = %d, %v; want 0", got, err)
		}
	})
}
