package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldOn is the walk of task a, which merges, on the plan steps words, each `role` or `role:key`
// with the type of its role among Legion's or the type these tests' plans define it with
// (testRoleTypes), running at step at: the walk the return out of awaiting_children reads, whose
// task stood at the held start's place through the wait.
func heldOn(at int, words ...string) Walk {
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(words))
	for i, word := range words {
		role, key, _ := strings.Cut(word, ":")
		steps[i] = record.PlanStep{Task: "a", Position: i + 1, Role: role, AgentKey: key, Type: seedTypeOf(roles, role)}
	}
	return Walk{Stored: true, Task: "a", Steps: steps, Line: record.Line(steps, true), Merges: true, State: record.TaskRunning, Place: stepPlace(at)}
}

// A held testing, reviewing, step or accepting comes back as the step right after the last step of
// the type implementation at or before its place, whatever that step's role is called, since every
// round after that step ran on the head it made and on a base without the children's merges; a
// held step of that type comes back at its own place, unrebuilt, and so does a held start with no
// such step at or before it, as a task's first acceptance before its implementation does. Today's
// line keeps testing.
//
// Each expectation is the test's own, by place, phase and whether the start comes back past the
// implementation (a rebuilt return). The breaks it catches: a rule keyed on the first literal
// implementing phase sends the repeated implementer's reviewer and acceptance back to the first
// tester, finds no implementation on a plan whose implementation is a role the plan defines, sends a
// held custom implementation back to the review before it, and rebuilds a held custom implementation
// that follows the implementer; a rule on the first step of the type implementation sends the mixed
// plan's reviewer back to the checker; and a rule on the task's last such step, wherever the held
// start stands, returns a reviewer before that step as itself.
func TestAHeldStartReturnsAfterTheLastImplementationStepAtOrBeforeIt(t *testing.T) {
	t.Parallel()
	repeated := []string{"implementer", "tester", "implementer", "reviewer", "acceptance:owner"}
	mixed := []string{"implementer", "checker", "coder", "linter", "reviewer"}
	customLater := []string{"implementer", "reviewer", "coder", "checker"}
	earlyAcceptance := []string{"acceptance:owner", "implementer", "reviewer", "acceptance:owner"}
	earlyCustom := []string{"acceptance:owner", "coder", "reviewer", "acceptance:owner"}
	for _, tc := range []struct {
		name  string
		w     Walk
		held  phase.Phase
		place int
		back  phase.Phase
		past  bool
	}{
		{"today's line, a held testing", todaysWalk(), phase.Testing, 3, phase.Testing, true},
		{"today's line, a held reviewing", todaysWalk(), phase.Reviewing, 3, phase.Testing, true},
		{"today's line, a held accepting", todaysWalk(), phase.Accepting, 3, phase.Testing, true},
		{"today's line, a held planning", todaysWalk(), phase.Planning, 1, phase.Planning, false},
		{"today's line, a held implementing", todaysWalk(), phase.Implementing, 2, phase.Implementing, false},
		{"no tester step, a held reviewing", heldOn(2, "implementer", "reviewer"), phase.Reviewing, 2, phase.Reviewing, true},
		{"no tester step, a held accepting", heldOn(3, "implementer", "reviewer", "acceptance:owner"), phase.Accepting, 2, phase.Reviewing, true},
		{"the reviewer before the tester, a held testing", heldOn(3, "implementer", "reviewer", "tester", "acceptance:owner"), phase.Testing, 2, phase.Reviewing, true},
		{"no step between the implementer's and a held accepting", heldOn(2, "implementer", "acceptance:owner"), phase.Accepting, 2, phase.Accepting, true},
		{"no implementation step", heldOn(2, "reviewer", "acceptance:owner"), phase.Accepting, 2, phase.Accepting, false},
		{"the held start before the implementer's", heldOn(1, "reviewer", "implementer", "tester"), phase.Reviewing, 1, phase.Reviewing, false},
		{"a repeated implementer, the tester between them held", heldOn(2, repeated...), phase.Testing, 2, phase.Testing, true},
		{"a repeated implementer, the reviewer after the second held", heldOn(4, repeated...), phase.Reviewing, 4, phase.Reviewing, true},
		{"a repeated implementer, the acceptance held", heldOn(5, repeated...), phase.Accepting, 4, phase.Reviewing, true},
		{"a custom implementation, the reviewer held", heldOn(3, "coder", "tester", "reviewer"), phase.Reviewing, 2, phase.Testing, true},
		{"a custom implementation, the acceptance held", heldOn(3, "coder", "reviewer", "acceptance:owner"), phase.Accepting, 2, phase.Reviewing, true},
		{"a custom implementation after the implementer, the reviewer held", heldOn(5, mixed...), phase.Reviewing, 4, phase.Step, true},
		{"a custom implementation after the implementer, the checker before it held", heldOn(2, mixed...), phase.Step, 2, phase.Step, true},
		{"a custom implementation held at its own place", heldOn(3, customLater...), phase.Step, 3, phase.Step, false},
		{"a custom implementation later, the reviewer before it held", heldOn(2, customLater...), phase.Reviewing, 2, phase.Reviewing, true},
		{"a custom implementation later, the checker after it held", heldOn(4, customLater...), phase.Step, 4, phase.Step, true},
		{"a custom implementation right after the implementer, held", heldOn(2, "implementer", "coder", "checker"), phase.Step, 2, phase.Step, false},
		{"a custom implementation last, the reviewer before it held", heldOn(3, "implementer", "tester", "reviewer", "coder"), phase.Reviewing, 2, phase.Testing, true},
		{"an acceptance before the implementer's, held", heldOn(1, earlyAcceptance...), phase.Accepting, 1, phase.Accepting, false},
		{"an acceptance after the implementer's and the reviewer, held", heldOn(4, earlyAcceptance...), phase.Accepting, 3, phase.Reviewing, true},
		{"an acceptance before a custom implementation, held", heldOn(1, earlyCustom...), phase.Accepting, 1, phase.Accepting, false},
		{"an acceptance after a custom implementation and the reviewer, held", heldOn(4, earlyCustom...), phase.Accepting, 3, phase.Reviewing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			place, back, past := tc.w.returnPlace(tc.held)
			if place != stepPlace(tc.place) || back != tc.back || past != tc.past {
				t.Fatalf("the return of a held %s on %v = %+v as %s, past the implementation %t; want step %d as %s, past %t",
					tc.held, tc.w.Line, place, back, past, tc.place, tc.back, tc.past)
			}
		})
	}
}
