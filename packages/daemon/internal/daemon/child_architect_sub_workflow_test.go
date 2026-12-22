package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Without the binding fence the queued start creates the child's architect before its declaring
// task starts. The unbound control runs the same start against an otherwise identical child.
func TestABoundChildsArchitectStartWaitsForTheDeclaringTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound bool
	}{
		{name: "unbound child starts at once"},
		{name: "bound child keeps its start until the declaring task starts", bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			child := rig.member(doorChild, doorRoot, phase.Planning, "in_progress", "V")
			rig.put(child)
			token := mustClaimToken(t, child.Key, claim.RoleArchitect)
			now := time.Now().UTC()
			var rowID int64
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.bound {
					version := record.PlanVersion{Issue: doorRoot, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
						ArtifactID: "9ee1878e-18f8-4681-9265-7b6f9d209ba0", GivenAt: now, GivenBy: mustClaimToken(t, doorRoot, claim.RoleArchitect)}
					task := record.PlanTask{Issue: doorRoot, Generation: 1, PlanVersion: 1, Task: "group", BlockID: "block-group",
						Owner: "architect", State: record.TaskWaiting}
					if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, nil); err != nil {
						return err
					}
					binding := record.SubWorkflow{Issue: doorRoot, Generation: 1, Task: task.Task, BlockID: task.BlockID, Child: child.Key,
						Owner: task.Owner, Revision: 1}
					if err := rig.records.PutSubWorkflows(ctx, tx, doorRoot, 1, []record.SubWorkflow{binding}); err != nil {
						return err
					}
				}
				start := mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: child.Tree,
					Role: claim.RoleArchitect, Generation: child.GenerationOf("start", claim.RoleArchitect)}, now)
				var err error
				rowID, err = rig.records.EnqueueID(ctx, tx, start)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			rig.drain()
			if tc.bound {
				if launches := launchesSince(rig.rt, token, 0); len(launches) != 0 {
					t.Fatalf("the bound child's architect launched before its declaring task: %+v", launches)
				}
				if _, found := rig.sup.Machine(token); found {
					t.Fatal("the waiting row created the child's claim")
				}
				var attempts int
				if err := rig.pool.QueryRow(rig.ctx, `select attempts from outbox where id = $1`, rowID).Scan(&attempts); err != nil || attempts == 0 {
					t.Fatalf("start row %d must remain queued after an attempt: attempts = %d, %v", rowID, attempts, err)
				}
				if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					return rig.records.MarkSubWorkflowStarted(ctx, tx, child.Key)
				}); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the original start to finish after the declaring task starts", func() bool {
					rig.drain()
					return rig.architectStarts(child.Key) == 0
				})
			}
			launches := launchesSince(rig.rt, token, 0)
			if len(launches) != 1 || launches[0].Method != "Spawn" {
				t.Fatalf("the child's existing architect token %s got launches %+v; want one spawn", token, launches)
			}
			machine, found := rig.sup.Machine(token)
			if !found || machine.Claim().LastStartRow != rowID {
				t.Fatalf("the original start row %d did not launch the child's architect", rowID)
			}
			if left := rig.architectStarts(child.Key); left != 0 {
				t.Fatalf("the completed start left %d architect start rows; want none", left)
			}
		})
	}
}
