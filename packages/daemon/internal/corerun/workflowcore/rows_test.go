package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A row the core changed is written back to the record row it was read from: a role's row of no
// step, which stands for its step's row until the step's entry moves it there, stays the row of no
// step, and no row of the step is made beside it.
func TestARowReadAsTheRowOfNoStepIsWrittenBackThere(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer"})
	})
	r.carry("review", func(s *workflow.State) {
		s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: "legion-legion-legion-208-reviewer",
			Commit: "h4", Record: "rec-review", Version: 1, Completed: ms(epoch)})
	})
	if n := r.count(`select count(*) from phases where issue = $1 and role = 'reviewer' and step_task = '' and step_place = 0 and handoff_record = 'rec-review'`, issueKey); n != 1 {
		t.Errorf("reviewer rows of no step holding the review = %d, want 1", n)
	}
	if n := r.count(`select count(*) from phases where issue = $1 and role = 'reviewer' and step_task = 'default'`, issueKey); n != 0 {
		t.Errorf("reviewer rows of the step = %d, want none: the row of no step stands for it", n)
	}
}

// The first task took the issue branch. Starting its dependent gives the latter its own
// branch before queuing the join.
func TestATaskTheStepStartsGetsItsBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false,
			contractTask{id: "input", roles: []string{"implementer"}},
			contractTask{id: "default", needs: []string{"input"}, roles: []string{"planner", "implementer"}}); err != nil {
			return err
		}
		return standTask(ctx, tx, "input", contractStep(1), record.TaskDone)
	})
	r.carry("start", func(s *workflow.State) {
		for i, task := range s.Tasks {
			if task.ID == "default" {
				s.Tasks[i].At, s.Tasks[i].State, s.Tasks[i].Wait, s.Tasks[i].JoinAttempt = 1, workflow.TaskRunning, workflow.WaitJoin, 1
			}
		}
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "planner", Place: 1, Phase: workflow.Planning}})
	branch := claim.TaskBranchOfGive(issueKey, "default", 1)
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and task = 'default' and branch = $2`, issueKey, branch); n != 1 {
		t.Fatalf("dependent tasks on branch %s = %d, want 1", branch, n)
	}
}
