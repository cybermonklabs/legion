package workflow

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

// The answer to the news of an issue in accepting names the phases a move back reaches: the phases
// of the steps of its task before the acceptance that stand once there, and no other
// (MoveBackTargets). The default steps name the four phases before accepting, reviewing among
// them; `implementer reviewer acceptance:owner` names implementing and reviewing, and neither
// planning nor testing, which that task has no step for. `implementer checker linter
// acceptance:owner` names implementing alone: its two steps of roles the deployment defines both
// run as step, and a move back to step is refused there, since it does not say which of them. One
// such step before the acceptance and one after it leave one step of step before it, which the
// answer names. A line with no step before an acceptance, or with no acceptance, is an error, so
// no answer names no move back.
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
		{name: "a line with no acceptance", line: line(phase.Implementing, phase.Reviewing)},
		{name: "an acceptance with no step before it", line: line(phase.Accepting, phase.Implementing)},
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
