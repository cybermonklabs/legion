package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The answer to the news of an issue in accepting names the phases a move back reaches: the phases
// of the steps of its task before the acceptance the task stands at that stand once there, and no
// other (MoveBackTargets). The default steps name the four phases before accepting, reviewing
// among them; `implementer reviewer acceptance:owner` names implementing and reviewing, and
// neither planning nor testing, which that task has no step for. `implementer checker linter
// acceptance:owner` names implementing alone: its two steps of roles the deployment defines both
// run as step, and a move back to step is refused there, since it does not say which of them. One
// such step before the acceptance and one after it leave one step of step before it, which the
// answer names. A role at two acceptances standing at the second names the phases before the
// second, the first acceptance among them. A line with no step before the acceptance the task
// stands at is an error, so no answer names no move back.
func TestMoveBackTargetsAreThePhasesOfTheStepsBeforeTheAcceptance(t *testing.T) {
	t.Parallel()
	line := func(steps ...phase.Phase) []phase.Phase { return append(steps, phase.Retro, phase.Merging) }
	for _, tc := range []struct {
		name string
		line []phase.Phase
		at   int
		want []phase.Phase
	}{
		{name: "the default steps", line: phase.Order, at: 5, want: []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing}},
		{name: "implementer reviewer acceptance:owner", line: line(phase.Implementing, phase.Reviewing, phase.Accepting), at: 3,
			want: []phase.Phase{phase.Implementing, phase.Reviewing}},
		{name: "implementer acceptance:owner tester", line: line(phase.Implementing, phase.Accepting, phase.Testing), at: 2,
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker linter acceptance:owner", line: line(phase.Implementing, phase.Step, phase.Step, phase.Accepting), at: 4,
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker acceptance:owner linter", line: line(phase.Implementing, phase.Step, phase.Accepting, phase.Step), at: 3,
			want: []phase.Phase{phase.Implementing, phase.Step}},
		{name: "acceptance at two steps, standing at the second", line: line(phase.Implementing, phase.Accepting, phase.Reviewing, phase.Accepting), at: 4,
			want: []phase.Phase{phase.Implementing, phase.Accepting, phase.Reviewing}},
		{name: "an acceptance with no step before it", line: line(phase.Accepting, phase.Implementing), at: 1},
		{name: "no line", at: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MoveBackTargets(tc.line, tc.at)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("MoveBackTargets(%v, %d) = %v, want an error", tc.line, tc.at, got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("MoveBackTargets(%v, %d) = %v, %v; want %v", tc.line, tc.at, got, err, tc.want)
			}
		})
	}
}
