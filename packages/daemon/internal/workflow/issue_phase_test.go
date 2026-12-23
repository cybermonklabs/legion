package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// issuePhaseLine is the line each walk of these tests walks: the steps `planner implementer
// tester reviewer acceptance:owner`, then Legion's retro and merge, so step 1 runs as planning,
// step 2 as implementing, step 3 as testing, step 4 as reviewing and step 5 as accepting.
var issuePhaseLine = plan.Line([]plan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"},
	{Role: "acceptance", Key: "owner"}}, true)

// standsAt is a stored walk of task id on issuePhaseLine, in state at place, held for reason where
// it is held.
func standsAt(id string, state record.TaskState, place record.TaskPlace, reason record.HoldReason) Walk {
	return Walk{Stored: true, Task: id, Line: issuePhaseLine, Merges: true, State: state, Place: place, HoldReason: reason}
}

// An issue whose plan holds several tasks stands where its least finished work stands: each task
// done or left, done; else the phase of its running task that comes first in today's order, a step
// of a role the issue's plan defines at the place of implementing; else, where no task runs and one
// is held or stopped, held from the phase of the first such task in that order, for that task's
// hold reason, or task-stopped for a stopped task; else, each task that is not done waiting,
// admitted. A held task is read by its state (record.TaskHeld) and its own hold reason.
//
// The fault it catches is an issue whose slot or status follows the wrong task (its control:
// issuePhaseOfTasks answering the last running task's phase, which answers reviewing for the first
// case, and the issue would give its slot back while task a implements).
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
