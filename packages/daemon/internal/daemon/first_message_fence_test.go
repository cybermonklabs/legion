package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAFirstMessageStartRechecksTheTaskAndRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		left bool
	}{
		{name: "the task left the workflow", left: true},
		{name: "the role was removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAgentStartRig(t, false)
			putTwoStepPlan(t, rig)
			rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
			token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
			row := firstMessageRow(t, rig, token, time.Now())
			if err := store.Transact(context.Background(), rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row.ID, err = rig.runner.records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the first-message start: %v", err)
			}
			if err := store.Transact(context.Background(), rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.left {
					id := storedTaskID(t, tx, rig.runner.records, rig.issue.Key, 1, "p")
					return rig.runner.records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskLeft)
				}
				_, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 'p' and role = 'reviewer'`, rig.issue.Key)
				return err
			}); err != nil {
				t.Fatalf("change the task after its start was queued: %v", err)
			}
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("run the stale first-message start: %v", err)
			}
			if _, found := rig.runner.supervisor.Machine(token); found {
				t.Fatalf("the stale first-message start created claim %s", token)
			}
		})
	}
}
