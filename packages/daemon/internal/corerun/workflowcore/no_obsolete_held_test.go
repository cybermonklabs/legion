package workflowcore

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core keeps the task state held for two causes alone, the owner's stop and the stop of a lost
// role or model (R42), both of which the record writes as a stop (record.TaskStopped). A task the
// record holds for any other cause, its children, its worker's failed claim or an escalation of that
// claim, refuses no start, so the loader reads it as running at its place, as
// record.TaskState.RunningOrHeld already reads it. The last case is the control.
func TestNoObsoleteHeldState(t *testing.T) {
	t.Parallel()
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	planned := func(state record.TaskState, reason record.HoldReason) line {
		return line{task: record.PlanTask{Task: "a", State: state, HoldReason: reason, Place: at}, planned: true,
			steps: record.TodaysSteps, phases: phase.Order}
	}
	for _, c := range []struct {
		name  string
		line  line
		issue record.Issue
	}{
		{"hold 7: a task the record holds for its worker's failed claim reads as running", planned(record.TaskHeld, ""), record.Issue{}},
		{"hold 7: a task the record holds escalated reads as running", planned(record.TaskHeld, record.HoldReason("escalated")), record.Issue{}},
		{"hold 2: a task the record holds for its children reads as running", planned(record.TaskHeld, record.HoldReason("children")), record.Issue{}},
		{"hold 7: the one task of a held issue with no plan rows reads as running", line{steps: record.TodaysSteps, phases: phase.Order},
			record.Issue{Phase: phase.Implementing, Hold: &record.Hold{From: phase.Implementing}}},
		{"control: a running task reads as running", planned(record.TaskRunning, ""), record.Issue{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.line.state(c.issue); got != workflow.TaskRunning {
				t.Errorf("the task reads %s, want %s", got, workflow.TaskRunning)
			}
		})
	}
}
