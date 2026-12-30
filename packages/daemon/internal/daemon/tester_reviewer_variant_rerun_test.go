package daemon

// Tester rerun of the reviewer variants from 7d963d81 at a4430052 (B-1, B-2). Not for merge.

import (
	"context"
	"fmt"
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

func TestTesterRerunReviewerVariantFailedChildArchitectInItsOwnTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ownTree  bool
		liveFact bool
	}{
		{name: "parent tree, failure an earlier daemon applied"},
		{name: "own tree, failure an earlier daemon applied", ownTree: true},
		{name: "parent tree, failure this daemon applies", liveFact: true},
		{name: "own tree, failure this daemon applies", ownTree: true, liveFact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const root, child = "LEGION-1", "LEGION-2"
			rootIssue := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Admitted, Status: "in_progress", Generation: 1, Rank: "U"}
			childIssue := rootIssue
			childIssue.Key, childIssue.Parent, childIssue.Rank = child, new(root), "V"
			rig := newTodoMoveRig(t, rootIssue, childIssue)
			st := openOutboxStore(t, rig.pool)
			tree := root
			if tc.ownTree {
				tree = child
			}
			failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: tree, Issue: child,
				Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 3, Failure: "launches failed",
				FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
			if _, err := st.PutClaim(ctx, failed); err != nil {
				t.Fatal(err)
			}
			var handler intake.Handler = &outboxFactHandler{}
			if tc.liveFact {
				handler = rig.engine
			}
			applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State),
				intake.ClaimFailedOf(failed, rig.sup.deps.Limits), handler)
			w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
				bootStore: st, log: quietLogger(), limits: rig.sup.deps.Limits}
			for range 2 {
				if err := w.replayTerminal(ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			var starts int
			if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'role' = 'architect'`, child).Scan(&starts); err != nil {
				t.Fatal(err)
			}
			t.Logf("claim tree %s: %d architect starts queued, notices %v", tree, starts, queuedNotices(t, rig.pool))
			if starts != 1 {
				t.Fatalf("the failed child architect with claim tree %s has %d starts queued, want one retry", tree, starts)
			}
		})
	}
}

func TestTesterRerunReviewerVariantCarriedStartMeetsAFailedTaskArchitect(t *testing.T) {
	t.Parallel()
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprintf("ended task launch row %t", seeded), func(t *testing.T) {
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
			firstRefusal := clock.Now().Add(-2 * time.Hour)
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: firstRefusal.Add(time.Minute),
				Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
			if seeded {
				if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, child.Key); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, ended_at)
						select $1, 'owner', gen_random_uuid(), 1, $2, team_run, now() from task_issue_custody where issue = $1`, child.Key, string(failed.Token))
					return err
				}); err != nil {
					t.Fatalf("seed the ended task launch: %v", err)
				}
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			const task = "Your wait ended. Read the ask and continue the work."
			enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child.Key,
				record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect, Generation: child.Generation, Task: task}, clock.Now()))
			if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
				t.Fatal("the child's lifecycle lane did not drain")
			}
			got := machine.Claim()
			t.Logf("seeded %t: claim state %s generation %d locator %v pending %+v launches %d start rows %v",
				seeded, got.State, got.Generation, got.Locator, got.Pending, len(launchesSince(rig.rt, failed.Token, 0)), startRowsOf(t, rig.pool, child.Key))
			if got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 || got.Locator == nil {
				t.Fatalf("the failed architect after the start = %+v, want a process in generation %d", got, failed.Generation+1)
			}
			if launches := launchesSince(rig.rt, failed.Token, 0); len(launches) != 1 {
				t.Fatalf("the start launched the architect %+v, want one launch", launches)
			}
		})
	}
}
