package daemon

// Tester checks for INFRA-10356 at 70e49a98, second batch. Not for merge.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// B-1 at boot for the population base wrote: an owner-alone child architect holds task custody, and
// base wrote its claim in the child's own tree. The boot repair retries it in the parent's tree.
func TestTesterH4AFailedTaskCustodyChildArchitectInItsOwnTreeIsRetriedAtBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownTree bool
		applied bool
	}{
		{name: "the parent's tree, a failure no daemon applied"},
		{name: "the child's own tree, a failure no daemon applied", ownTree: true},
		{name: "the parent's tree, a failure an earlier daemon applied", applied: true},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true, applied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := testerH4OnTheStoreChild(t, 2*time.Second)
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			failedAt := clock.Now()
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: tree,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: "launch refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: failedAt,
				Session: "ses_child_architect", SessionFile: "/sessions/child-architect.jsonl"}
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
			if held, err := holds.TaskClaimsHeld(rig.ctx, []claim.Token{failed.Token}); err != nil || !held[failed.Token] {
				t.Fatalf("premise: the claim's task custody is %v, %v; want held", held, err)
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			if tc.applied {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), intake.ClaimFailedOf(failed, rig.sup.deps.Limits), &outboxFactHandler{})
			}
			w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
				bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
			for range 2 {
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			starts := roleStartRows(t, rig.pool, child.Key, claim.RoleArchitect)
			t.Logf("claim tree %s, applied %t: starts %+v, notices %v", tree, tc.applied, starts, queuedNotices(t, rig.pool))
			if len(starts) != 1 || starts[0].request.RetryFailedLaunch == nil || starts[0].request.Tree != root.Key {
				t.Fatalf("the boot queued the architect starts %+v for the failed task-custody child architect in tree %s, want one retry in tree %s",
					starts, tree, root.Key)
			}
			clock.advance(65 * time.Second)
			if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
				t.Fatal("the child's lifecycle lane did not drain")
			}
			testwait.Returns(t, "the architect's decisions", machine.Wait)
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the task-custody architect = %+v with launches %+v, want one launch in tree %s",
					got, launchesSince(rig.rt, failed.Token, 0), root.Key)
			}
		})
	}
}

// B-1, the retry through the outbox, for a failed claim an earlier daemon stored in the child's own tree.
// The machine is loaded from the stored row, as after a restart, so the outbox's retry sees the own tree.
// createPinnedForTest would admit the claim again, and AdmitClaim moves a failed claim to its issue's
// current tree (store/tree_lifecycle.go:101-114), which hides the own tree from the outbox.
func TestTesterH4AStoredOwnTreeFailedChildArchitectIsRetriedThroughTheOutbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ownTree, live bool
	}{
		{name: "the parent's tree, a failure an earlier daemon applied"},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true},
		{name: "the parent's tree, a failure this daemon applies", live: true},
		{name: "the child's own tree, a failure this daemon applies", ownTree: true, live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := testerH4OnTheStoreChild(t, 2*time.Second)
			rig.sup.store = holds
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			failedAt := clock.Now()
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: tree,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: "launch refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: failedAt,
				Session: "ses_child_architect", SessionFile: "/sessions/child-architect.jsonl"}
			if _, err := holds.PutClaim(rig.ctx, failed); err != nil {
				t.Fatal(err)
			}
			machine, release, found, err := rig.sup.MachineOf(rig.ctx, failed.Token)
			if release != nil {
				t.Cleanup(release)
			}
			if err != nil || !found {
				t.Fatalf("load the stored claim: found %t, %v", found, err)
			}
			if got := machine.Claim(); got.Tree != tree || got.State != supervise.StateFailed {
				t.Fatalf("premise: the loaded claim is %s in tree %s, want failed in tree %s", got.State, got.Tree, tree)
			}
			fact := intake.ClaimFailedOf(failed, rig.sup.deps.Limits)
			if tc.live {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, rig.engine)
			} else {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, &outboxFactHandler{})
				w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
					bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			starts := roleStartRows(t, rig.pool, child.Key, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].request.RetryFailedLaunch == nil || starts[0].request.Tree != root.Key {
				t.Fatalf("the failure queued the architect starts %+v, want one retry in tree %s", starts, root.Key)
			}
			drain := func(at time.Time) {
				t.Helper()
				clock.advance(at.Sub(clock.Now()))
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatalf("the child's lifecycle lane did not drain at %s", at)
				}
				testwait.Returns(t, "the architect's decisions", machine.Wait)
			}
			const due = 64 * time.Second // never ready: the launch backoff's cap, 2 s doubled five times
			drain(failedAt.Add(due - time.Microsecond))
			if got := machine.Claim(); got.State != supervise.StateFailed || len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("before its delay the architect is %s with launches %+v, want still failed", got.State, launchesSince(rig.rt, failed.Token, 0))
			}
			drain(failedAt.Add(due))
			got := machine.Claim()
			t.Logf("stored claim tree %s, live %t: after the delay the claim is %s in tree %s at generation %d, launches %d",
				tree, tc.live, got.State, got.Tree, got.Generation, len(launchesSince(rig.rt, failed.Token, 0)))
			if got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 || got.Locator == nil ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the architect stored in tree %s = %+v with launches %+v, want one launch in tree %s at generation %d",
					tree, got, launchesSince(rig.rt, failed.Token, 0), root.Key, failed.Generation+1)
			}
		})
	}
}

// B-2 crossed with B-1 on a stored claim: a carried start relaunches a failed task-custody child architect
// that has no queued retry, with the machine loaded from the stored row, so the own tree reaches the outbox.
func TestTesterH4ACarriedStartRelaunchesAStoredFailedTaskCustodyArchitectInEitherTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownTree bool
	}{{name: "the parent's tree"}, {name: "the child's own tree", ownTree: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := testerH4OnTheStoreChild(t, time.Millisecond)
			rig.sup.store = holds
			rig.sup.deps.Limits.LaunchFailures = 2
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			firstRefusal := clock.Now().Add(-2 * time.Hour)
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: tree,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: firstRefusal.Add(time.Minute),
				Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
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
			if _, err := holds.PutClaim(rig.ctx, failed); err != nil {
				t.Fatal(err)
			}
			machine, release, found, err := rig.sup.MachineOf(rig.ctx, failed.Token)
			if release != nil {
				t.Cleanup(release)
			}
			if err != nil || !found {
				t.Fatalf("load the stored claim: found %t, %v", found, err)
			}
			if got := machine.Claim(); got.Tree != tree || got.State != supervise.StateFailed {
				t.Fatalf("premise: the loaded claim is %s in tree %s, want failed in tree %s", got.State, got.Tree, tree)
			}
			const task = "Your wait ended. Read the ask and continue the work."
			enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child.Key,
				record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect, Generation: child.Generation, Task: task}, clock.Now()))
			if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
				t.Fatal("the child's lifecycle lane did not drain")
			}
			testwait.Returns(t, "the architect's decisions", machine.Wait)
			got := machine.Claim()
			t.Logf("stored claim tree %s: state %s tree %s generation %d launches %d", tree, got.State, got.Tree, got.Generation,
				len(launchesSince(rig.rt, failed.Token, 0)))
			if got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 || got.Locator == nil ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 || got.Pending == nil || got.Pending.Task != task {
				t.Fatalf("the failed architect stored in tree %s after the carried start = %+v, want one launch in tree %s at generation %d holding the start's work",
					tree, got, root.Key, failed.Generation+1)
			}
		})
	}
}
