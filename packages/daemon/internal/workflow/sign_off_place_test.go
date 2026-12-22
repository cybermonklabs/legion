package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A sign-off's refusal over children names the step a held acceptance goes back to from the
// acceptance its task stands at, by the rule the return out of awaiting_children follows
// (Walk.returnPlace), and not from the task's first acceptance. On a task that accepts before its
// implementation and again last, the last acceptance goes back to the review between them; the
// first goes back to itself, the start it held, with no step named.
func TestASignOffRefusalOverChildrenNamesTheReturnOfTheAcceptanceItsTaskStandsAt(t *testing.T) {
	t.Parallel()
	held := acceptanceHold{code: signOffChildOpen, names: "LEGION-209 (todo)"}
	line := []phase.Phase{phase.Accepting, phase.Implementing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging}
	for _, tc := range []struct {
		name  string
		place int
		says  string
	}{
		{name: "the last acceptance", place: 4, says: "goes back by itself to the start it held, a held acceptance as reviewing; otherwise sign off again."},
		{name: "the first acceptance", place: 1, says: "goes back by itself to the start it held; otherwise sign off again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := Walk{Stored: true, Task: "a", Line: line, Merges: true, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: tc.place}}
			result, refuses := held.refusal(actSignOff, "LEGION-208", heldAcceptanceBack(w))
			if !refuses || result.Refusal == nil || !strings.Contains(result.Refusal.Message, tc.says) {
				t.Fatalf("the sign-off's refusal at the acceptance at place %d = %t, %+v; want it to say %q", tc.place, refuses, result.Refusal, tc.says)
			}
		})
	}
}
