package workflow

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var issuePhaseLine = plan.Line([]plan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"},
	{Role: "acceptance", Key: "owner"}}, true)

func standsAt(id string, state record.TaskState, place record.TaskPlace, reason record.HoldReason) Walk {
	return Walk{Stored: true, Task: id, Line: issuePhaseLine, Merges: true, State: state, Place: place, HoldReason: reason}
}

func TestTheIssueStandsAtTheFirstPhaseOfItsRunningTasks(t *testing.T) {
	t.Parallel()
	noAct := record.TaskPlace{}
	stepLine := []phase.Phase{phase.Step, phase.Testing, phase.Retro, phase.Merging}
	for _, tc := range []struct {
		name  string
		tasks []Walk
		phase phase.Phase
		hold  *record.Hold
	}{
		{"a implementing and b reviewing",
			[]Walk{standsAt("a", record.TaskRunning, stepPlace(2), ""), standsAt("b", record.TaskRunning, stepPlace(4), "")},
			phase.Implementing, nil},
		{"a reviewing and b implementing",
			[]Walk{standsAt("a", record.TaskRunning, stepPlace(4), ""), standsAt("b", record.TaskRunning, stepPlace(2), "")},
			phase.Implementing, nil},
		{"a done and b reviewing",
			[]Walk{standsAt("a", record.TaskDone, stepPlace(5), ""), standsAt("b", record.TaskRunning, stepPlace(4), "")},
			phase.Reviewing, nil},
		{"a stopped at reviewing and b testing",
			[]Walk{standsAt("a", record.TaskStopped, stepPlace(4), ""), standsAt("b", record.TaskRunning, stepPlace(3), "")},
			phase.Testing, nil},
		{"a held at implementing and b testing",
			[]Walk{standsAt("a", record.TaskHeld, stepPlace(2), ""), standsAt("b", record.TaskRunning, stepPlace(3), "")},
			phase.Testing, nil},
		{"a stopped at reviewing and b waiting on it",
			[]Walk{standsAt("a", record.TaskStopped, stepPlace(4), ""), standsAt("b", record.TaskWaiting, noAct, "")},
			phase.Held, &record.Hold{From: phase.Reviewing, Reason: record.HoldTaskStopped}},
		{"a held, escalated, at testing and b stopped at implementing",
			[]Walk{standsAt("a", record.TaskHeld, stepPlace(3), record.HoldEscalated), standsAt("b", record.TaskStopped, stepPlace(2), "")},
			phase.Held, &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}},
		{"a held, escalated, at reviewing and b waiting",
			[]Walk{standsAt("a", record.TaskHeld, stepPlace(4), record.HoldEscalated), standsAt("b", record.TaskWaiting, noAct, "")},
			phase.Held, &record.Hold{From: phase.Reviewing, Reason: record.HoldEscalated}},
		{"a held by a failed claim at testing and b done",
			[]Walk{standsAt("a", record.TaskHeld, stepPlace(3), ""), standsAt("b", record.TaskDone, stepPlace(5), "")},
			phase.Held, &record.Hold{From: phase.Testing}},
		{"a done and b left",
			[]Walk{standsAt("a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge}, ""), standsAt("b", record.TaskLeft, stepPlace(2), "")},
			phase.Done, nil},
		{"a and b waiting",
			[]Walk{standsAt("a", record.TaskWaiting, noAct, ""), standsAt("b", record.TaskWaiting, noAct, "")},
			phase.Admitted, nil},
		{"a at a step of the deployment's role and b testing",
			[]Walk{{Stored: true, Task: "a", Line: stepLine, Merges: true, State: record.TaskRunning, Place: stepPlace(1)},
				standsAt("b", record.TaskRunning, stepPlace(3), "")},
			phase.Step, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, hold := issuePhaseOfTasks(tc.tasks)
			if got != tc.phase || !reflect.DeepEqual(hold, tc.hold) {
				t.Fatalf("the issue of %s stands in %s with hold %+v, want %s with hold %+v", tc.name, got, hold, tc.phase, tc.hold)
			}
		})
	}
}
