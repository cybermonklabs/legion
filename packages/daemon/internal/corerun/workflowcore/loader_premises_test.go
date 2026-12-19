package workflowcore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The loader gives each running step of the issue (State.RunningAgents) as an occupant of a task of
// State.Tasks that runs and waits for nothing at a step of its line (1 <= At <= len(Line)), or runs
// and waits for its join, one occupant per task in ascending task order. This is the Lean copy's
// premise Occupants (Cores/Workflow/Progress.lean), which guarantee 1 reads at a fact's first state
// where no hold stands (InvL, ProgressStated.lean) and M2's release reads through Inv: an occupant
// names the task that holds its agent. The state is a planned run at implementing: task default runs
// its implementer's step, place 2, and the implementer's running step is the one occupant.
//
// The fault it catches: an occupant loaded against a task the state does not hold, or against a task
// that stands at no step, waits for its agent or its attestation, or has finished. The same rig with
// the issue's plan rows deleted (as TestAnIssueWithNoPlanRowsIsItsOneTask deletes them) loads the
// occupant "default" against the issue's one task "", and this test then fails.
func TestEveryLoadedOccupantNamesAnIdleTaskAtAStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	s := r.load(workflow.NewRestart(0))
	if !s.RunningAgentsKnown || len(s.RunningAgents) == 0 {
		t.Fatalf("the load gives no occupant (known %v, occupants %+v): the implementer's running step is this case's premise",
			s.RunningAgentsKnown, s.RunningAgents)
	}
	ids := make([]string, len(s.Tasks))
	for i, task := range s.Tasks {
		ids[i] = task.ID
	}
	for i, o := range s.RunningAgents {
		if i > 0 && s.RunningAgents[i-1].Task >= o.Task {
			t.Errorf("the occupants %+v are not one per task in ascending task order", s.RunningAgents)
		}
		k := slices.IndexFunc(s.Tasks, func(task workflow.Task) bool { return task.ID == o.Task })
		if k < 0 {
			t.Errorf("occupant %+v names task %q, which the loaded tasks %q do not hold", o, o.Task, ids)
			continue
		}
		task := s.Tasks[k]
		idleAtStep := task.State == workflow.TaskRunning && task.Wait == "" && task.At >= 1 && task.At <= int64(len(task.Line))
		joining := task.State == workflow.TaskRunning && task.Wait == workflow.WaitJoin
		if !idleAtStep && !joining {
			t.Errorf("occupant %+v names task %q, %s at place %d of %d waiting for %q; want it running and waiting for nothing at a step, or for its join",
				o, task.ID, task.State, task.At, len(task.Line), task.Wait)
		}
	}
}

// A planned task whose passed head is set loads with PassedHeadOnMain false: #10082's loader makes no
// ancestry read of a passed head against the head of the issue's base branch (Core.task reads the
// passed head and nothing of main), so every load gives false. This pins the Lean copy's premise
// AncestryWrite (Cores/Workflow/Fact.lean) at its vacuous instance on #10082: the engine's ancestry
// write, which may only set passedHeadOnMain and keep it set, writes false at every load. It holds
// until the loader makes the on-main ancestry read after the cutover; that read replaces this test
// with one of its own. The state is a planned run at testing whose task default passed its
// implementation at c1.
//
// The fault it catches: a loader that marks a passed head as on main with no ancestry read, which
// every reader of onMain (revocable, R7's refusal of a failure that is main's, the merge's gate)
// would read as work a person merged to main.
func TestLoadReadsNoPassedHeadOnMain(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetPassedHead(ctx, tx, issueKey, 7, "default", "c1")
	})
	s := r.load(workflow.NewRestart(0))
	if len(s.Tasks) != 1 || s.Tasks[0].ID != "default" || s.Tasks[0].PassedHead != "c1" {
		t.Fatalf("the load gives the tasks %+v, want task default at passed head c1: this case proves nothing", s.Tasks)
	}
	if s.Tasks[0].PassedHeadOnMain {
		t.Fatalf("task default at passed head c1 loads PassedHeadOnMain true; want false: #10082's loader makes no ancestry read")
	}
}
