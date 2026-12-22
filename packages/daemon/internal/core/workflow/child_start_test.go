package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestChildTodoOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		phase                   Phase
		byArchitect, inWorkflow bool
		want                    ChildTodo
	}{
		{"the architect's first start", Admitted, true, true, ChildTodoFirstStart},
		{"a person's first start", Admitted, false, true, ChildTodoFirstStart},
		{"the architect's signal again on a running child", Planning, true, true, ChildTodoKeep},
		{"the architect's signal again in verifying", Verifying, true, true, ChildTodoKeep},
		{"the architect's signal again while it waits on its children", AwaitingChildren, true, true, ChildTodoKeep},
		{"the architect's signal on a started child out of the workflow", Implementing, true, false, ChildTodoObserve},
		{"a person's todo on a running child", Planning, false, true, ChildTodoReenter},
		{"the controller's todo on a running child out of the workflow", Implementing, false, false, ChildTodoReenter},
		{"the architect's todo on a held child", Held, true, true, ChildTodoReenter},
		{"the architect's todo on a done child", Done, true, false, ChildTodoReenter},
		{"the architect's todo on a record with no phase", "", true, true, ChildTodoReenter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChildTodoOf(tc.phase, tc.byArchitect, tc.inWorkflow); got != tc.want {
				t.Fatalf("ChildTodoOf(%q, architect %t, in workflow %t) = %q, want %q", tc.phase, tc.byArchitect, tc.inWorkflow, got, tc.want)
			}
		})
	}
}

// TestAStartedChildsTodoNeverStartsItAgain holds, for every phase, that only Admitted is a first
// start, and that the architect's signal on a child carrying a run that is not held never runs it
// again.
func TestAStartedChildsTodoNeverStartsItAgain(t *testing.T) {
	t.Parallel()
	for _, current := range phase.All {
		p := Phase(current)
		for _, byArchitect := range []bool{false, true} {
			for _, inWorkflow := range []bool{false, true} {
				got := ChildTodoOf(p, byArchitect, inWorkflow)
				if (got == ChildTodoFirstStart) != (p == Admitted) {
					t.Errorf("ChildTodoOf(%q, %t, %t) = %q: only an admitted child starts first", p, byArchitect, inWorkflow, got)
				}
				carriesRun := p != Admitted && p != Done && p != Held
				if byArchitect && carriesRun && got == ChildTodoReenter {
					t.Errorf("ChildTodoOf(%q, architect, %t) re-enters a started child", p, inWorkflow)
				}
			}
		}
	}
}
