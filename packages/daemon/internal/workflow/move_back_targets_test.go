package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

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
			want: []phase.Phase{phase.Implementing, phase.Step}},
		{name: "implementer checker acceptance:owner linter", line: line(phase.Implementing, phase.Step, phase.Accepting, phase.Step),
			want: []phase.Phase{phase.Implementing, phase.Step}},
		{name: "implementer implementer acceptance:owner", line: line(phase.Implementing, phase.Implementing, phase.Accepting),
			want: []phase.Phase{phase.Implementing}},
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
