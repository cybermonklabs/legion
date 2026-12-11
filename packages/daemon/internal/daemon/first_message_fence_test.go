package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAFirstMessageStartRechecksTheTaskAndRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "the task stopped", stop: true},
		{name: "the role was removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAgentStartRig(t, false)
			putTwoStepPlan(t, rig)
			rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger())
			token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
			row := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
				Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer, Agent: "step:2:p",
				Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
			}, time.Now())
			if err := store.Transact(context.Background(), rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row.ID, err = rig.runner.records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the first-message start: %v", err)
			}
			if err := store.Transact(context.Background(), rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.stop {
					return rig.runner.records.StopTask(ctx, tx, rig.issue.Key, 1, "p", "the owner stopped it")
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
