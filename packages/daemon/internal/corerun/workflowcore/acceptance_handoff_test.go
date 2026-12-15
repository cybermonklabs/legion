package workflowcore_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The move out of the owner's acceptance carries the architect's report, and the acceptance hands
// on no handoff: it raises no entry and writes no completion, so its report is empty. The core's
// settle of attestations makes that move once the sign-off passed the acceptance, and its carrier
// starts the step after accepting on that empty report, though the record holds no row of it: the
// task stands at that place, running, with that step's role started. A worker's report the record
// does not hold is still an error (the second case): only the acceptance's empty report stands for
// a row the record has none of.
//
// The fault it catches is a carrier that asks the record for the acceptance's completion (its
// control: handoffOf with no acceptanceHandoff), under which the first case fails on "the record
// holds no completed row of that report", as every sign-off the daemon's gate walked did.
func TestTheMoveOutOfTheOwnersAcceptanceStartsOnItsEmptyReport(t *testing.T) {
	t.Parallel()
	moveOut := func(t *testing.T, report workflow.Handoff) (*rig, int64, error) {
		t.Helper()
		r := newRig(t, phase.Accepting, nil)
		task := r.load(workflow.NewRestart(0)).Tasks[0]
		accepting := slicesIndexPhase(task.Line, workflow.Accepting)
		if accepting < 0 || accepting+1 >= len(task.Line) {
			t.Fatalf("the default line %+v holds no place after accepting", task.Line)
		}
		at := int64(accepting + 2)
		next := task.Line[at-1]
		owe := workflow.Owe{Claim: next.Claim, Role: next.Role, Task: "default", Place: at, Phase: next.Phase, Entry: 1, Report: report}
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At = at },
			workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe)).
			Apply(t.Context(), issueKey, "out-of-accepting", workflowcore.Event(issueKey, workflow.NewRestart(0)))
		return r, at, err
	}

	t.Run("the acceptance's empty report", func(t *testing.T) {
		r, at, err := moveOut(t, workflow.Handoff{Role: "architect"})
		if err != nil {
			t.Fatalf("the move out of accepting on the acceptance's empty report: %v", err)
		}
		task := r.load(workflow.NewRestart(0)).Tasks[0]
		if task.At != at || task.State != workflow.TaskRunning {
			t.Errorf("the task stands at place %d, %s; want place %d, running", task.At, task.State, at)
		}
		role := task.Line[at-1].Role
		var started bool
		for _, start := range r.starts() {
			started = started || start.Op == "start" && string(start.Role) == role
		}
		if !started {
			t.Errorf("the outbox holds the starts %+v, want the %s's start at place %d", r.starts(), role, at)
		}
	})

	t.Run("a worker's report the record does not hold", func(t *testing.T) {
		_, _, err := moveOut(t, workflow.Handoff{Word: "implementation", Version: 3, Role: "implementer", Session: "ses-gone", Head: "c9",
			Summary: "built", Body: `{"head":"c9"}`})
		if err == nil || !strings.Contains(err.Error(), "holds no completed row of that report") {
			t.Fatalf("the move on a worker's report the record does not hold answered %v, want the missing row refused", err)
		}
	})
}

// slicesIndexPhase is the index of the first step of line at phase p, -1 for none.
func slicesIndexPhase(line []workflow.LineStep, p workflow.Phase) int {
	for i, step := range line {
		if step.Phase == p {
			return i
		}
	}
	return -1
}
