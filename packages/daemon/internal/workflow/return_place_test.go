package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A held start returns according to its own line, including lines without a tester or an implementer.
func TestAHeldStartReturnsAsTheFirstStepAfterTheImplementersAtOrBeforeIt(t *testing.T) {
	t.Parallel()
	today := []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting}
	noTester := []phase.Phase{phase.Implementing, phase.Reviewing}
	noTesterAccepted := []phase.Phase{phase.Implementing, phase.Reviewing, phase.Accepting}
	reviewFirst := []phase.Phase{phase.Implementing, phase.Reviewing, phase.Testing, phase.Accepting}
	acceptedOnly := []phase.Phase{phase.Implementing, phase.Accepting}
	noImplementer := []phase.Phase{phase.Reviewing, phase.Accepting}
	beforeImplementer := []phase.Phase{phase.Reviewing, phase.Implementing, phase.Testing}
	for _, tc := range []struct {
		name  string
		steps []phase.Phase
		held  phase.Phase
		want  phase.Phase
	}{
		{"today's line, a held testing", today, phase.Testing, phase.Testing},
		{"today's line, a held reviewing", today, phase.Reviewing, phase.Testing},
		{"today's line, a held accepting", today, phase.Accepting, phase.Testing},
		{"today's line, a held planning", today, phase.Planning, phase.Planning},
		{"today's line, a held implementing", today, phase.Implementing, phase.Implementing},
		{"no tester step, a held reviewing", noTester, phase.Reviewing, phase.Reviewing},
		{"no tester step, a held accepting", noTesterAccepted, phase.Accepting, phase.Reviewing},
		{"the reviewer before the tester, a held testing", reviewFirst, phase.Testing, phase.Reviewing},
		{"no step between the implementer's and a held accepting", acceptedOnly, phase.Accepting, phase.Accepting},
		{"no implementer's step", noImplementer, phase.Accepting, phase.Accepting},
		{"the held start before the implementer's", beforeImplementer, phase.Reviewing, phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := Walk{Line: append(append([]phase.Phase{}, tc.steps...), phase.Retro, phase.Merging), Merges: true}
			if _, got, _ := w.returnPlace(tc.held); got != tc.want {
				t.Fatalf("the return of a held %s on %v = %s, want %s", tc.held, tc.steps, got, tc.want)
			}
		})
	}
}
