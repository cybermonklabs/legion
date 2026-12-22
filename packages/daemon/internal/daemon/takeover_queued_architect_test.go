package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTakeoverSettlesAnOlderArchitectStartWithoutLaunchingItsClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                       string
		taken, moved, retro, stale bool
		wantLaunch                 bool
	}{
		{name: "ordinary workflow start", wantLaunch: true},
		{name: "ordinary row from an older run", stale: true},
		{name: "ordinary start after a kept-parent takeover", taken: true},
		{name: "ordinary start after a changed-parent takeover", taken: true, moved: true},
		{name: "a retro still bound to its old claim", taken: true, moved: true, retro: true, wantLaunch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldRoot, issue := retroRunningTree(), retroClosedChild()
			receiver := oldRoot
			receiver.Key, receiver.Tree = "LEGION-300", "LEGION-300"
			if !tc.retro {
				issue.Phase, issue.Status = phase.Implementing, "in_progress"
			}
			r := newRetroOutboxRig(t, []record.Issue{oldRoot, receiver, issue})
			machine, token := r.claimOfSession(issue, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon, retroArchitectSession)
			before := machine.Claim()
			generation := issue.Generation
			if tc.stale {
				generation--
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{
				Op: "start", Role: claim.RoleArchitect, Tree: issue.Tree, Generation: generation,
			}, r.runner.now())
			if tc.retro {
				row = retroStart(t, issue, claim.RoleArchitect, r.openRetroAfterClose(issue, token), 0)
			}
			enqueueOutbox(t, r.pool, r.records, row)
			if tc.taken {
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if tc.moved {
						if _, err := tx.Exec(ctx, `update issues set parent = $2 where key = $1`, issue.Key, receiver.Key); err != nil {
							return err
						}
					}
					return r.records.PutIssueManager(ctx, tx, issue.Key, record.Manager{
						Tree: receiver.Key, ManagedAway: tc.moved, Operation: "95683b41-a6c9-4432-9a28-468e31d6bfe9",
					})
				}); err != nil {
					t.Fatalf("record the takeover before executing the queued row: %v", err)
				}
			}
			var id int64
			if err := r.pool.QueryRow(r.ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id); err != nil {
				t.Fatalf("read the queued start: %v", err)
			}
			leased := claimedRow(t, r.runner, id)
			if err := r.runner.execute(r.ctx, leased); err != nil {
				t.Fatalf("execute queued start %d: %v", id, err)
			}
			r.runner.settle(r.ctx, leased, nil)
			if _, remains := outboxRowOf(t, r.pool, id); remains {
				t.Fatalf("the start row %d did not finish", id)
			}
			after := machine.Claim()
			if !tc.wantLaunch {
				if after.LastStartRow != before.LastStartRow || after.State != before.State || after.Generation != before.Generation ||
					len(r.rt.CallsOf("Spawn"))+len(r.rt.CallsOf("Resume")) != 0 {
					t.Fatalf("ineligible row %d reached the architect: state %s, launch %d, last start %d", id, after.State, after.Generation, after.LastStartRow)
				}
				return
			}
			if after.LastStartRow != id || after.State == supervise.StateSuspended || after.Tree != issue.Tree {
				t.Fatalf("row %d left the claim %s in %s with last start %d, want a launch in %s", id, after.State, after.Tree, after.LastStartRow, issue.Tree)
			}
			relaunchedInSession(t, r.rt, token, retroArchitectSession)
			if tc.retro {
				heldRetroTask(t, machine, id, issue, issue.Generation)
			}
		})
	}
}
