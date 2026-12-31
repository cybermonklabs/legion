package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAFailedChildArchitectHasOneRetryAcrossEarlierStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		retries bool
		task    string
	}{
		{name: "the original row finishes"},
		{name: "the original row backs off", retries: true},
		{name: "the original row still owes its task", retries: true, task: "Check the child's open test cases."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
			child := root
			child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
			rig := newTodoMoveRig(t, root, child).onTheStore()
			outboxTreeStore(t, rig.pool, child.Key)
			planner := mustClaimToken(t, child.Key, claim.RolePlanner)
			locator, err := rig.rt.Spawn(rig.ctx, runtime.SpawnSpec{
				Claim: planner, Tree: child.Key, Issue: child.Key, Role: claim.RolePlanner, Generation: 1, TaskScope: true,
			})
			if err != nil {
				t.Fatalf("launch the child task's planner: %v", err)
			}
			turn := time.Now().UTC().Truncate(time.Microsecond)
			worker, _, err := createPinnedForTest(t, rig.sup, rig.ctx, supervise.Claim{
				Token: planner, Project: "legion", Tree: child.Key, Issue: child.Key, Role: claim.RolePlanner,
				State: supervise.StateWorking, Generation: 1, Session: "ses-child-planner", Locator: &locator, LastTurnStart: turn,
			})
			if err != nil {
				t.Fatalf("record the planner working in its own tree: %v", err)
			}
			clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
			rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
			rig.sup.deps.Limits.LaunchFailures = 2
			firstRefusal := clock.Now().Add(-2 * time.Minute)
			due := firstRefusal.Add(time.Hour)
			start := record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect, Generation: child.Generation, Task: tc.task}
			original := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, child.Key, start, time.Now().Add(-time.Minute)))
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2, LastStartRow: original.ID,
				Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: clock.Now(),
				Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			factID := terminalEventID(failed, failed.State)
			fact := intake.ClaimFailedOf(failed, rig.sup.deps.Limits)
			applyFact(t, rig.pool, terminalSource, factID, fact, rig.engine)
			var replacement int64
			if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and (payload->>'retryFailedLaunch')::bigint = $2`,
				child.Key, int64(failed.Generation)).Scan(&replacement); err != nil {
				t.Fatalf("find the start for the failed launch: %v", err)
			}
			drain := func() {
				t.Helper()
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatal("the child's lifecycle lane did not drain")
				}
			}
			drain()
			if got := machine.Claim().Generation; got != failed.Generation {
				t.Fatalf("the retry started generation %d while the original row was leased, want failed generation %d", got, failed.Generation)
			}
			if tc.retries {
				err = rig.runner.retry(rig.ctx, original, errors.New("the launcher refused the process"))
			} else {
				err = rig.runner.finish(rig.ctx, original, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			clock.advance(due.Sub(clock.Now()) - time.Millisecond)
			drain()
			if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("the architect before its launch window expires = %+v, want the same failed launch and no process", got)
			}
			var nextAt time.Time
			if err := rig.pool.QueryRow(rig.ctx, `select next_at from outbox where id = $1`, replacement).Scan(&nextAt); err != nil || !nextAt.Equal(due) {
				t.Fatalf("the saved retry schedules row %d at %s before release, want %s: %v", replacement, nextAt, due, err)
			}
			clock.advance(due.Sub(clock.Now()))
			drain()
			got := machine.Claim()
			if got.Generation != failed.Generation+1 || got.Locator == nil || got.State != supervise.StateLaunching {
				t.Fatalf("the claim after the retry deadline = %+v, want a process in generation %d", got, failed.Generation+1)
			}
			if got.LastStartRow != replacement {
				t.Fatalf("row %d launched the replacement; want only the retry row %d to launch it", got.LastStartRow, replacement)
			}
			applyFact(t, rig.pool, terminalSource, factID, fact, rig.engine)
			var lastDue *time.Time
			if err := rig.pool.QueryRow(rig.ctx, `select max(next_at) from outbox
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, child.Key).Scan(&lastDue); err != nil {
				t.Fatalf("read when the remaining start is due: %v", err)
			}
			if lastDue != nil {
				clock.advance(max(0, lastDue.Sub(clock.Now())))
				drain()
			}
			pending := machine.Claim().Pending
			if tc.task != "" && (pending == nil || pending.Task != tc.task || pending.Generation != child.Generation) {
				t.Fatalf("the recovered architect holds %+v, want the original task on workflow generation %d", pending, child.Generation)
			}
			if got := launchesSince(rig.rt, failed.Token, 0); len(got) != 1 || got[0].Method != "Spawn" {
				t.Fatalf("the original start and its successor launched the architect %+v, want one spawn", got)
			}
			got = worker.Claim()
			openTurn, open := got.OpenTurn()
			if got.State != supervise.StateWorking || got.Locator == nil || got.Locator.Incarnation != locator.Incarnation ||
				got.Generation != 1 || got.Session != "ses-child-planner" || !open || !openTurn.Equal(turn) {
				t.Fatalf("the planner after its architect's retry = %+v, want the same session and process still in its turn", got)
			}
			for _, call := range rig.rt.CallsOf("Stop") {
				if call.Locator.Claim == planner {
					t.Fatalf("the architect's retry stopped the planner's process: %+v", call)
				}
			}
			if got := launchesSince(rig.rt, planner, 1); len(got) != 0 {
				t.Fatalf("the architect's retry relaunched the planner: %+v", got)
			}
			if left := startRowsOf(t, rig.pool, child.Key); len(left) != 0 {
				t.Fatalf("start rows after the replacement = %v, want none", left)
			}
		})
	}
}

func TestAStartThatCarriesWorkRelaunchesAFailedChildArchitectThatHasNoRetryQueued(t *testing.T) {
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
	firstRefusal := clock.Now().Add(-2 * time.Hour)
	failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
		Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
		Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: firstRefusal.Add(time.Minute),
		Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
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
	if got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 || got.Locator == nil || got.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the failed architect after the start = %+v, want a process in generation %d with fresh budgets", got, failed.Generation+1)
	}
	if launches := launchesSince(rig.rt, failed.Token, 0); len(launches) != 1 {
		t.Fatalf("the start launched the architect %+v, want one launch", launches)
	}
	if got.Pending == nil || got.Pending.Task != task {
		t.Fatalf("the relaunched architect holds %+v, want the start's work", got.Pending)
	}
	if left := startRowsOf(t, rig.pool, child.Key); len(left) != 0 {
		t.Fatalf("start rows after the relaunch = %v, want none", left)
	}
}

func TestAStartThatCarriesWorkRelaunchesAFailedChildArchitectWithTaskLaunchHistory(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name   string
		seeded bool
	}{{name: "no task launch"}, {name: "an ended task launch", seeded: true}} {
		t.Run(history.name, func(t *testing.T) {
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
			if history.seeded {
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
			if got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 || got.Locator == nil {
				t.Fatalf("the failed architect after the start = %+v, want a process in generation %d", got, failed.Generation+1)
			}
			if launches := launchesSince(rig.rt, failed.Token, 0); len(launches) != 1 {
				t.Fatalf("the start launched the architect %+v, want one launch", launches)
			}
			if got.Pending == nil || got.Pending.Task != task {
				t.Fatalf("the relaunched architect holds %+v, want the start's work", got.Pending)
			}
		})
	}
}

func TestAFailedChildArchitectWhoseFailureChargedNoLaunchFailureIsRetriedAfterAnIncreasingDelay(t *testing.T) {
	t.Parallel()
	const tooLarge = "launch refused, charged no launch failure: the architect's system prompt is too large"
	const provider = "a provider error that cannot clear ended the turn: invalid_api_key"
	for _, tc := range []struct {
		name      string
		cause     supervise.FailureCause
		failure   string
		failedAgo []time.Duration
		wantDelay time.Duration
	}{
		{name: "a system prompt too large to launch, no failure before it", cause: supervise.CauseLaunchRefused,
			failure: tooLarge, wantDelay: 2 * time.Second},
		{name: "a permanent provider error, one failure in the hour before it", cause: supervise.CauseProviderError,
			failure: provider, failedAgo: []time.Duration{-time.Minute}, wantDelay: 4 * time.Second},
		{name: "a permanent provider error, three failures in the hour before it", cause: supervise.CauseProviderError,
			failure: provider, failedAgo: []time.Duration{-50 * time.Minute, -10 * time.Minute, -time.Second}, wantDelay: 16 * time.Second},
		{name: "a system prompt too large to launch, seven failures in the hour before it", cause: supervise.CauseLaunchRefused,
			failure: tooLarge, failedAgo: []time.Duration{-7 * time.Minute, -6 * time.Minute, -5 * time.Minute, -4 * time.Minute,
				-3 * time.Minute, -2 * time.Minute, -time.Minute}, wantDelay: 64 * time.Second},
		{name: "a permanent provider error, its failures an hour or more before it", cause: supervise.CauseProviderError,
			failure: provider, failedAgo: []time.Duration{-2 * time.Hour, -time.Hour}, wantDelay: 2 * time.Second},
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
			rig.sup.deps.Timeouts.LaunchBackoff = 2 * time.Second
			failedAt := clock.Now()
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: tc.failure, FailureCause: tc.cause, FailedAt: failedAt}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			for i, ago := range tc.failedAgo {
				earlier := failed
				earlier.Generation = uint64(10 + i)
				if _, err := rig.pool.Exec(rig.ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
					terminalSource, terminalEventID(earlier, supervise.StateFailed), failedAt.Add(ago)); err != nil {
					t.Fatalf("record the earlier failure at %s: %v", ago, err)
				}
			}
			applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State),
				intake.ClaimFailedOf(failed, rig.sup.deps.Limits), rig.engine)
			if starts := startRowsOf(t, rig.pool, child.Key); len(starts) != 1 {
				t.Fatalf("the failure queued the starts %v, want one retry", starts)
			}
			drain := func(at time.Time) {
				t.Helper()
				clock.advance(at.Sub(clock.Now()))
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatalf("the child's lifecycle lane did not drain at %s", at)
				}
			}
			drain(failedAt.Add(tc.wantDelay - time.Microsecond))
			if got := machine.Claim(); got.State != supervise.StateFailed || len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("%s after its failure the architect is %s with launches %+v, want still failed and no launch until %s",
					tc.wantDelay-time.Microsecond, got.State, launchesSince(rig.rt, failed.Token, 0), tc.wantDelay)
			}
			drain(failedAt.Add(tc.wantDelay))
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("%s after its failure the architect is %+v with launches %+v, want one launch in generation %d",
					tc.wantDelay, got, launchesSince(rig.rt, failed.Token, 0), failed.Generation+1)
			}
		})
	}
}
