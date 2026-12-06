package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Entry numbers rise across every row of a role, but a different agent's step does not make this
// worker's served entry another step's. The comparison reads the stored worker through the same
// rule as the step-worker fences, including both spellings of the role's own claim.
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
			got, err := OtherStepsEntry(tc.rows, tc.row, issue)
			if err != nil || got != tc.want {
				t.Fatalf("OtherStepsEntry = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}
