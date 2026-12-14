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


// A task the step starts gets its branch first, as the engine's start of a ready task gives it: the
// one task of the plan, waiting with no branch, takes the issue's own branch when the step starts
// it waiting for its join.
func TestATaskTheStepStartsGetsItsBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'waiting', branch = '' where issue = $1`, issueKey)
		return err
	})
	r.carry("start", func(s *workflow.State) {
		s.Tasks[0].Wait, s.Tasks[0].JoinAttempt = workflow.WaitJoin, s.Tasks[0].JoinAttempt+1
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "planner", Place: 1, Phase: workflow.Planning}})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and branch = $2`, issueKey, claim.IssueBranch(issueKey)); n != 1 {
		t.Fatalf("tasks on the issue's own branch = %d, want the started task's", n)
	}
}