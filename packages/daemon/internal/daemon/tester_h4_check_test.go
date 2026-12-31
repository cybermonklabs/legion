package daemon

// Tester checks for INFRA-10356 at 70e49a98. Not for merge.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// B-1, the notice: a failed child architect claim an earlier daemon wrote in the child's own tree
// tells the child's parent architect, as the same failure in the parent's tree does.
func TestTesterH4AFailedChildArchitectInItsOwnTreeTellsItsParent(t *testing.T) {
	t.Parallel()
	const root, parent, child = "LEGION-1", "LEGION-2", "LEGION-4"
	for _, tc := range []struct {
		name    string
		ownTree bool
	}{{name: "the parent's tree"}, {name: "the child's own tree", ownTree: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			issue := func(key string, parent *string) record.Issue {
				return record.Issue{Key: key, Tree: root, Parent: parent, Phase: phase.Admitted,
					Generation: 1, Status: "in_progress", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "V"}
			}
			rig := newTodoMoveRig(t, issue(root, nil), issue(parent, new(root)), issue(child, new(parent)))
			architectClaimOn(t, rig.sup, root, supervise.StateReady, "ses_grandparent")
			architectClaimOn(t, rig.sup, parent, supervise.StateReady, "ses_parent")
			st := openOutboxStore(t, rig.pool)
			rig.sup.store = st
			tree := root
			if tc.ownTree {
				tree = child
			}
			failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Role: claim.RoleArchitect,
				Issue: child, Tree: tree, Project: "legion", State: supervise.StateFailed, Generation: 7,
				Failure: "the launch was repeatedly refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
			if _, err := st.PutClaim(ctx, failed); err != nil {
				t.Fatal(err)
			}
			applyFact(t, rig.pool, "supervise", terminalEventID(failed, failed.State),
				intake.ClaimFailedOf(failed, rig.sup.deps.Limits), rig.engine)
			queued := queuedNotices(t, rig.pool)
			publisher := &outboxPublisher{}
			rig.runner.notices = publisher
			if drained, _ := rig.runner.drain(ctx, child, record.LaneKinds(record.LaneBoard)); !drained {
				t.Fatal("the child's notice lane did not drain")
			}
			want := []string{architectTopic(t, parent)}
			t.Logf("claim tree %s: queued notices %v; published to %v", tree, queued, publisher.topics())
			if got := publisher.topics(); !slices.Equal(got, want) {
				t.Fatalf("the failure of the child architect whose claim names tree %s was sent to %v (queued %v), want %v",
					tree, got, queued, want)
			}
		})
	}
}

func testerH4OnTheStoreChild(t *testing.T, launchBackoff time.Duration) (*todoMoveRig, record.Issue, record.Issue, *heldClock, *store.Store) {
	t.Helper()
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
	rig := newTodoMoveRig(t, root, child).onTheStore()
	outboxTreeStore(t, rig.pool, child.Key)
	clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
	rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
	rig.sup.deps.Timeouts.LaunchBackoff = launchBackoff
	holds := openOutboxStore(t, rig.pool)
	rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
		return childArchitectRetryHolds(ctx, holds, c, generation)
	}
	rig.sup.deps.TaskClaim = func(ctx context.Context, token claim.Token) (bool, error) {
		return store.TaskClaimHeld(ctx, rig.pool, token)
	}
	return rig, root, child, clock, holds
}

// B-1, the retry: live and at boot, the retry of a failed child architect claim in the child's own
// tree moves the claim to the parent's tree and launches it, with the production retry gate wired.
func TestTesterH4AFailedChildArchitectInItsOwnTreeIsRetriedInItsParentsTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ownTree, boot bool
	}{
		{name: "the parent's tree, a failure this daemon applies"},
		{name: "the child's own tree, a failure this daemon applies", ownTree: true},
		{name: "the parent's tree, a failure an earlier daemon applied", boot: true},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true, boot: true},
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
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			fact := intake.ClaimFailedOf(failed, rig.sup.deps.Limits)
			if tc.boot {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, &outboxFactHandler{})
				w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
					bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			} else {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, rig.engine)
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
			t.Logf("claim tree %s, boot %t: after the delay the claim is %s in tree %s at generation %d, launches %d, starts %+v",
				tree, tc.boot, got.State, got.Tree, got.Generation, len(launchesSince(rig.rt, failed.Token, 0)),
				roleStartRows(t, rig.pool, child.Key, claim.RoleArchitect))
			if got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 || got.Locator == nil ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the architect = %+v with launches %+v, want one launch in tree %s at generation %d",
					got, launchesSince(rig.rt, failed.Token, 0), root.Key, failed.Generation+1)
			}
		})
	}
}

// B-2 crossed with B-1: a carried start relaunches a failed task-custody child architect that has no
// queued retry, in both trees, with the production retry gate wired.
func TestTesterH4ACarriedStartRelaunchesAFailedTaskCustodyArchitectInEitherTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownTree bool
	}{{name: "the parent's tree"}, {name: "the child's own tree", ownTree: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, _ := testerH4OnTheStoreChild(t, time.Millisecond)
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
			testwait.Returns(t, "the architect's decisions", machine.Wait)
			got := machine.Claim()
			t.Logf("claim tree %s: state %s tree %s generation %d launches %d pending %+v", tree, got.State, got.Tree, got.Generation,
				len(launchesSince(rig.rt, failed.Token, 0)), got.Pending)
			if got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 || got.Locator == nil ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 || got.Pending == nil || got.Pending.Task != task {
				t.Fatalf("the failed architect after the carried start = %+v, want one launch in tree %s at generation %d holding the start's work",
					got, root.Key, failed.Generation+1)
			}
		})
	}
}

// B-3 / R49 "Failed wanted attempts retry with increasing delay to the existing cap": the same failure
// comes back on each retry, through the real machine. The rig's launch backoff is 1 ms (cap 32 ms).
// The outbox reads the held clock, so a retry row waits for the delay itself. A new outbox row is due at the
// database's now(), so the held clock starts ahead of the wall clock, and the architect registers on it.
func TestTesterH4ARepeatedChildArchitectFailureWaitsLongerEachTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ready bool
	}{
		{name: "the retried architect fails again before it is ready"},
		{name: "the retried architect fails again soon after it is ready", ready: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskNativeChildArchitectRig(t)
			clock := &childArchitectRetryClock{&heldClock{at: time.Now().UTC().Add(30 * time.Second).Truncate(time.Microsecond)}}
			rig.sup.deps.Clock = clock
			rig.runner.now = clock.Now
			rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
				return childArchitectRetryHolds(ctx, rig.sup.store, c, generation)
			}
			base := rig.sup.deps.Timeouts.LaunchBackoff
			if base != time.Millisecond {
				t.Fatalf("premise: the rig's launch backoff is %s, want 1ms", base)
			}
			tooLarge := &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1 << 22, Frame: 1 << 23}
			machine := admitChildForArchitectRetry(rig)
			token := machine.Claim().Token
			resumes := func() int {
				n := 0
				for _, call := range launchesSince(rig.rt, token, 0) {
					if call.Method == "Resume" {
						n++
					}
				}
				return n
			}
			failAfterReady := func() supervise.Claim {
				t.Helper()
				clock.advance(500 * time.Microsecond)
				before := machine.Claim()
				if before.State != supervise.StateReady || before.Locator == nil {
					t.Fatalf("premise: the architect before its failure = %+v, want it ready", before)
				}
				rig.rt.ScriptResume(fake.SpawnResult{Err: tooLarge})
				_ = machine.Handle(rig.ctx, supervise.RuntimeObservation{
					Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: clock.Now()},
				})
				testwait.Returns(t, "the architect's failure", machine.Wait)
				failed := machine.Claim()
				if failed.State != supervise.StateFailed {
					t.Fatalf("premise: the architect after its process died and its resume was refused = %+v, want failed", failed)
				}
				rig.drain()
				return failed
			}
			stillFailed := func(failed supervise.Claim, at time.Time) bool {
				t.Helper()
				drainChildArchitectRetry(rig, clock, at)
				got := machine.Claim()
				return got.State == supervise.StateFailed && got.Generation == failed.Generation
			}
			first := failAfterReady()
			t.Logf("first failure at %s, %s after it was ready (launch %d, launch failure times %v); parent notices %d", first.FailedAt,
				first.FailedAt.Sub(first.LastReady), first.Generation, first.LaunchFailureTimes, len(testerH4ParentFailureNotices(rig)))
			if !stillFailed(first, first.FailedAt.Add(base-time.Microsecond)) {
				t.Fatalf("premise: the first retry started before its delay of %s: %+v", base, machine.Claim())
			}
			if !tc.ready {
				rig.rt.ScriptResume(fake.SpawnResult{Err: tooLarge})
			}
			if stillFailed(first, first.FailedAt.Add(base)) {
				t.Fatalf("premise: the first retry did not start at its delay of %s: %+v, starts %+v", base, machine.Claim(),
					roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect))
			}
			calls := resumes()
			if tc.ready {
				drainChildArchitectRetry(rig, clock, first.FailedAt.Add(time.Minute))
			} else {
				drainChildArchitectRetry(rig, clock, first.FailedAt.Add(2*base))
			}
			t.Logf("the first retry resumed the architect %d times; claim %s at launch %d", resumes(), machine.Claim().State, machine.Claim().Generation)
			var second supervise.Claim
			if tc.ready {
				rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
				rig.drain()
				second = failAfterReady()
			} else {
				rig.drain()
				second = machine.Claim()
				if second.State != supervise.StateFailed || second.Generation == first.Generation {
					t.Fatalf("premise: the retry whose resume was refused = %+v, want a second failure (resumes %d)", second, resumes()-calls)
				}
			}
			t.Logf("second failure at %s (launch %d), last ready %s, %s before it, launch failure times %v; parent notices %d", second.FailedAt,
				second.Generation, second.LastReady, second.FailedAt.Sub(second.LastReady), second.LaunchFailureTimes, len(testerH4ParentFailureNotices(rig)))
			if !stillFailed(second, second.FailedAt.Add(base)) {
				t.Fatalf("the second failure's retry started %s after it, the delay of the first failure's retry: the delay did not increase (claim %s at launch %d)",
					base, machine.Claim().State, machine.Claim().Generation)
			}
			if stillFailed(second, second.FailedAt.Add(32*base)) {
				t.Fatalf("the second failure's retry did not start by the cap %s: %+v", 32*base, machine.Claim())
			}
		})
	}
}

func testerH4ParentFailureNotices(rig *childArchitectRig) []record.Notice {
	var failures []record.Notice
	for _, notice := range rig.noticesTo(doorRoot) {
		if notice.Kind == "worker-died" && notice.Role == claim.RoleArchitect {
			failures = append(failures, notice)
		}
	}
	return failures
}
