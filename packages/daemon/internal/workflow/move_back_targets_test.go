package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestMoveBackTargetsAreThePhasesOfTheStepsBeforeTheAcceptance(t *testing.T) {
	t.Parallel()
	line := func(steps ...phase.Phase) []phase.Phase { return append(steps, phase.Retro, phase.Merging) }
	for _, tc := range []struct {
		name  string
		line  []phase.Phase
		place int
		want  []phase.Phase
	}{
		{name: "the default steps", line: phase.Order, want: []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing}},
		{name: "implementer reviewer acceptance:owner", line: line(phase.Implementing, phase.Reviewing, phase.Accepting), place: 3,
			want: []phase.Phase{phase.Implementing, phase.Reviewing}},
		{name: "implementer acceptance:owner tester", line: line(phase.Implementing, phase.Accepting, phase.Testing), place: 2,
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker linter acceptance:owner", line: line(phase.Implementing, phase.Step, phase.Step, phase.Accepting), place: 4,
			want: []phase.Phase{phase.Implementing, phase.Step, phase.Step}},
		{name: "implementer checker acceptance:owner linter", line: line(phase.Implementing, phase.Step, phase.Accepting, phase.Step), place: 3,
			want: []phase.Phase{phase.Implementing, phase.Step}},
		{name: "implementer implementer acceptance:owner", line: line(phase.Implementing, phase.Implementing, phase.Accepting), place: 3,
			want: []phase.Phase{phase.Implementing, phase.Implementing}},
		{name: "an acceptance with no step before it", line: line(phase.Accepting, phase.Testing), place: 1, want: []phase.Phase{}},
		{name: "the task stands at a different step", line: line(phase.Accepting, phase.Testing), place: 2},
		{name: "a line with no acceptance", line: line(phase.Implementing, phase.Reviewing), place: 2},
		{name: "no line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := Walk{Line: tc.line}
			if tc.place != 0 {
				w.Stored, w.Place = true, record.TaskPlace{Kind: record.PlaceStep, Position: tc.place}
			}
			got, err := acceptanceBackTargets(w)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("move-back choices for %v at %d = %v, want an error", tc.line, tc.place, got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("move-back choices for %v at %d = %v, %v; want %v", tc.line, tc.place, got, err, tc.want)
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
