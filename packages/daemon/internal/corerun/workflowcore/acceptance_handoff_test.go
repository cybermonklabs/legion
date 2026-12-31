package workflowcore_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestTheMoveOutOfTheOwnersAcceptanceStartsOnItsEmptyReport(t *testing.T) {
	t.Parallel()
	moveOut := func(t *testing.T, report workflow.Handoff) (*rig, int64, error) {
		t.Helper()
		r := newRig(t, phase.Accepting)
		task := r.load(workflow.Event{}).Tasks[0]
		accepting := slicesIndexPhase(task.Line, workflow.Accepting)
		if accepting < 0 || accepting+1 >= len(task.Line) {
			t.Fatalf("the default line %+v holds no place after accepting", task.Line)
		}
		at := int64(accepting + 2)
		next := task.Line[at-1]
		owe := workflow.Owe{Claim: next.Claim, Role: next.Role, Task: "default", Place: at, Phase: next.Phase, Entry: 1, Report: report}
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At = at },
			workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe)).
			Apply(t.Context(), issueKey, "out-of-accepting", workflowcore.Event(issueKey, workflow.Event{}))
		return r, at, err
	}

	t.Run("the acceptance's empty report", func(t *testing.T) {
		r, at, err := moveOut(t, workflow.Handoff{Role: "architect"})
		if err != nil {
			t.Fatalf("the move out of accepting on the acceptance's empty report: %v", err)
		}
		task := r.load(workflow.Event{}).Tasks[0]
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

func slicesIndexPhase(line []workflow.LineStep, p workflow.Phase) int {
	for i, step := range line {
		if step.Phase == p {
			return i
		}
	}
	return -1
}
