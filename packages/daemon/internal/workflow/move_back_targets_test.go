package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The answer to the news of an issue in accepting names the phases a move back reaches: the phases
// of the steps of its task before the acceptance that stand once there, and no other
// (MoveBackTargets). The default steps name the four phases before accepting, reviewing among
// them; `implementer reviewer acceptance:owner` names implementing and reviewing, and neither
// planning nor testing, which that task has no step for. `implementer checker linter
// acceptance:owner` names implementing alone: its two steps of roles the issues' plans define both
// run as step, and a move back to step is refused there, since it does not say which of them. One
// such step before the acceptance and one after it leave one step of step before it, which the
// answer names. A task that needs other tasks and runs `acceptance:owner` first, which
// plan.Supported takes, reaches none, and its answer is the sign-off alone (acceptingAnswer). A
// line with no acceptance is an error.
//
// The fault it catches is the news of such a task in accepting answered with an error, which no
// send gets past (its control: MoveBackTargets's `if at < 0 {` read as `if at < 1 {`, under which
// the acceptance with no step before it is an error).
func TestMoveBackTargetsAreThePhasesOfTheStepsBeforeTheAcceptance(t *testing.T) {
	t.Parallel()
	line := func(steps ...phase.Phase) []phase.Phase { return append(steps, phase.Retro, phase.Merging) }
	for _, tc := range []struct {
		name string
		line []phase.Phase
		want []phase.Phase
	}{
		{name: "the default steps", line: phase.Order, want: []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing}},
		{name: "implementer reviewer acceptance:owner", line: line(phase.Implementing, phase.Reviewing, phase.Accepting),
			want: []phase.Phase{phase.Implementing, phase.Reviewing}},
		{name: "implementer acceptance:owner tester", line: line(phase.Implementing, phase.Accepting, phase.Testing),
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker linter acceptance:owner", line: line(phase.Implementing, phase.Step, phase.Step, phase.Accepting),
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker acceptance:owner linter", line: line(phase.Implementing, phase.Step, phase.Accepting, phase.Step),
			want: []phase.Phase{phase.Implementing, phase.Step}},
		{name: "an acceptance with no step before it", line: line(phase.Accepting, phase.Testing), want: []phase.Phase{}},
		{name: "a line with no acceptance", line: line(phase.Implementing, phase.Reviewing)},
		{name: "no line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MoveBackTargets(tc.line)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("MoveBackTargets(%v) = %v, want an error", tc.line, got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("MoveBackTargets(%v) = %v, %v; want %v", tc.line, got, err, tc.want)
			}
		})
	}
}

// An issue in accepting whose task has no step before the acceptance is answered its sign-off
// alone, with no move back (acceptingAnswer); one with steps before it is answered either.
func TestTheAcceptingAnswerOfATaskWithNoEarlierStepIsTheSignOffAlone(t *testing.T) {
	t.Parallel()
	if got, want := acceptingAnswer("it", []phase.Phase{}), "sign it off with `sign_off`; its task has no step before the acceptance to move it back to"; got != want {
		t.Errorf("acceptingAnswer with no move back = %q, want %q", got, want)
	}
	if got := acceptingAnswer("it", []phase.Phase{phase.Implementing}); !strings.Contains(got, "`request_backward_move` to move it back to implementing") {
		t.Errorf("acceptingAnswer with implementing = %q, want the move back to implementing named", got)
	}
}
