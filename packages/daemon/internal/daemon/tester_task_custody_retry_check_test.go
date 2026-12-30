package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Tester check for INFRA-10356 at a4430052. Not for merge.
//
// R49 for the production shape of an owner-alone child architect: its claim holds task custody
// (TestFirstLocalOwnerAloneTaskStartsTheChildArchitectInItsParentTree). The failure's own retry row
// relaunches it once after the retry delay, through production's launch gate and task-custody check.
func TestTesterCheckAFailedTaskCustodyChildArchitectIsRetriedAfterItsDelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		custody bool
	}{
		{name: "no task custody"},
		{name: "an ended task launch", custody: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
			child := root
			child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
			rig := newTodoMoveRig(t, root, child).onTheStore()
			outboxTreeStore(t, rig.pool, child.Key)
			clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
			rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
			rig.sup.deps.Limits.LaunchFailures = 2
			rig.sup.deps.TaskClaim = func(ctx context.Context, token claim.Token) (bool, error) {
				return store.TaskClaimHeld(ctx, rig.pool, token)
			}
			st, ok := rig.sup.deps.Store.(*store.Store)
			if !ok {
				t.Fatalf("premise: the supervisor's store is %T, want the production store", rig.sup.deps.Store)
			}
			rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
				return childArchitectRetryHolds(ctx, st, c, generation)
			}
			firstRefusal := clock.Now().Add(-2 * time.Minute)
			due := firstRefusal.Add(time.Hour)
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: clock.Now(),
				Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
			if tc.custody {
				if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, child.Key); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, ended_at)
						select $1, 'owner', gen_random_uuid(), 1, $2, team_run, now() from task_issue_custody where issue = $1`, child.Key, string(failed.Token))
					return err
				}); err != nil {
					t.Fatalf("seed the architect's ended task launch: %v", err)
				}
				if held, err := store.TaskClaimHeld(rig.ctx, rig.pool, failed.Token); err != nil || !held {
					t.Fatalf("premise: the architect holds task custody = %t, %v; want true", held, err)
				}
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), intake.ClaimFailedOf(failed, rig.sup.deps.Limits), rig.engine)
			var retries int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and (payload->>'retryFailedLaunch')::bigint = $2`,
				child.Key, int64(failed.Generation)).Scan(&retries); err != nil || retries != 1 {
				t.Fatalf("premise: the failure queued %d retries of launch %d (%v), want one", retries, failed.Generation, err)
			}
			drain := func() {
				t.Helper()
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatal("the child's lifecycle lane did not drain")
				}
			}
			drain()
			clock.advance(due.Sub(clock.Now()) - time.Millisecond)
			drain()
			if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("the architect before its retry delay ends = %+v, want the same failed launch and no process", got)
			}
			clock.advance(due.Sub(clock.Now()) + time.Minute)
			drain()
			got := machine.Claim()
			t.Logf("%s: after the delay the claim is %s at generation %d, locator %v, budgets %+v, launches %+v, start rows %v",
				tc.name, got.State, got.Generation, got.Locator, got.Budgets, launchesSince(rig.rt, failed.Token, 0), startRowsOf(t, rig.pool, child.Key))
			if got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 || got.Locator == nil || got.Budgets != (supervise.Budgets{}) {
				t.Fatalf("the architect after its retry delay = %+v, want a process in generation %d with fresh budgets", got, failed.Generation+1)
			}
			if launches := launchesSince(rig.rt, failed.Token, 0); len(launches) != 1 {
				t.Fatalf("the retry launched the architect %+v, want one launch", launches)
			}
			if left := startRowsOf(t, rig.pool, child.Key); len(left) != 0 {
				t.Fatalf("start rows after the retry = %v, want none", left)
			}
		})
	}
}
