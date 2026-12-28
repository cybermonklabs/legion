package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnOperatorsStopOfAClaimAnOutboxStartLaunchesHoldsWhenTheOutboxRunsAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	rt.InPod = true
	token := mustClaimToken(t, issue.Key, claim.RoleTester)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateQueued}); err != nil {
		t.Fatalf("create the queued tester: %v", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var spawns atomic.Int32
	rt.OnSpawn = func(ctx context.Context) error {
		if spawns.Add(1) > 1 {
			return nil
		}
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	var at atomic.Int64
	at.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, at.Load()) }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: now, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Work on it."}, now()))

	ran := make(chan error, 1)
	go func() { ran <- runner.RunOnce(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the start row's launch never reached the runtime")
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	stopped := make(chan error, 1)
	go func() {
		stopped <- m.Handle(context.Background(), supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true})
	}()
	waited := false
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop = %v", err)
		}
	case <-time.After(10 * time.Second):
		waited = true
		close(release)
		if err := testwait.Receive(t, "the stop after the launch was let through", stopped); err != nil {
			t.Fatalf("stop = %v", err)
		}
	}
	if err := testwait.Receive(t, "the outbox's run of the start row", ran); err != nil {
		t.Fatalf("the outbox's run of the start row = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got := m.Claim().State; got != supervise.StateQueued {
		t.Fatalf("after the stop the claim is %s, want queued", got)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Errorf("the start row whose launch the stop cut is left for a retry: %d rows, want 0", rows)
	}

	at.Add(int64(time.Hour))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("the outbox's next run = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got, n := m.Claim().State, len(rt.CallsOf("Spawn")); got != supervise.StateQueued || n != 1 {
		t.Fatalf("after the outbox's next run the claim is %s after %d spawns, want queued after 1", got, n)
	}
	if waited {
		t.Error("the stop waited 10 s behind the start row's launch, which it should have cut short")
	}
}

func TestAStartQueuedWhileTheStopCutsTheLaunchCanStillRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	claims := outboxTreeStore(t, pool, issue.Tree)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, claims, true)
	rt.InPod = true
	token := mustClaimToken(t, issue.Key, claim.RoleTester)
	m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the queued tester: %v", err)
	}
	entered, cut, finish := make(chan struct{}), make(chan error, 1), make(chan struct{})
	letLaunchReturn := sync.OnceFunc(func() { close(finish) })
	defer letLaunchReturn()
	var spawns atomic.Int32
	rt.OnSpawn = func(ctx context.Context) error {
		if spawns.Add(1) > 1 {
			return nil
		}
		close(entered)
		select {
		case <-ctx.Done():
			cut <- context.Cause(ctx)
			<-finish
			return ctx.Err()
		case <-finish:
			return nil
		}
	}
	now := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: func() time.Time { return now }, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Work on it."}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, start, now))
	ran := make(chan error, 1)
	go func() { ran <- runner.RunOnce(ctx) }()
	testwait.Receive(t, "the first outbox launch reaching the runtime", entered)
	stopped := make(chan error, 1)
	go func() {
		stopped <- m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByController, Asked: true})
	}()
	if cause := testwait.Receive(t, "the stop cutting the first launch", cut); !errors.Is(cause, supervise.ErrStartStopped) {
		t.Fatalf("launch cut by %v, want the stop's cause", cause)
	}
	start.Task = "Work on the later request."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, start, now))
	letLaunchReturn()
	if err := testwait.Receive(t, "the controller stop", stopped); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := testwait.Receive(t, "the cut launch's outbox run", ran); err != nil {
		t.Fatalf("run the first start: %v", err)
	}
	if got := m.Claim().State; got != supervise.StateQueued {
		t.Fatalf("after the stop: state %s, want queued", got)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the later start: %v", err)
	}
	if got, launches := m.Claim().State, spawns.Load(); got != supervise.StateLaunching || launches != 2 {
		t.Fatalf("after the later start: state %s after %d launch attempts, want launching after 2", got, launches)
	}
}

func TestAnOutboxLaunchThatWaitsOutItsFailedStartsRelaunchesAtItsHeldWakesDeadline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	claims := outboxTreeStore(t, pool, issue.Tree)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, claims, true)
	rt.InPod = true
	clock := &heldClock{at: time.Now()}
	sup.deps.Clock = clock
	sup.deps.Limits.LaunchFailures = 20
	token := mustClaimToken(t, issue.Key, claim.RoleTester)
	failed := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateFailed}
	now := clock.Now()
	for i := 19; i > 0; i-- {
		failed.LaunchFailureTimes = append(failed.LaunchFailureTimes, now.Add(-time.Duration(i)*time.Minute))
	}
	m, _, err := createPinnedForTest(t, sup, ctx, failed)
	if err != nil {
		t.Fatalf("create the failed claim: %v", err)
	}
	refused := false
	rt.OnSpawn = func(context.Context) error {
		if !refused {
			refused = true
			return errors.New("launch refused")
		}
		return nil
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: clock.Now, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Work on it."}, now))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	wake := m.View().WakeWaiting
	if wake == nil || wake.Kind != supervise.WakeLaunchHeld || len(rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("after the twentieth failure: wake %+v after %d launches, want a launch-held wake after one launch", wake, len(rt.CallsOf("Spawn")))
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("the refused start left %d outbox rows, want its one retry", rows)
	}
	clock.advance(5 * time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox before the wake is due: %v", err)
	}
	clock.advance(wake.At.Sub(clock.Now()) - time.Nanosecond)
	got, calls := m.View().WakeWaiting, len(rt.CallsOf("Spawn"))
	live, _ := clock.armed(wake.At.Sub(now))
	if calls != 1 || got == nil || got.Kind != supervise.WakeLaunchHeld || !got.At.Equal(wake.At) || live != 1 {
		t.Fatalf("just before the original deadline %v: %d launches, wake %+v, %d timers at that deadline; want one launch and the original wake",
			wake.At, calls, got, live)
	}
	clock.advance(time.Nanosecond)
	if fired := clock.fireKind(supervise.TimerRelaunch); fired != 1 {
		t.Fatalf("timers fired at the original deadline: %d, want 1", fired)
	}
	if got, calls := m.Claim().State, len(rt.CallsOf("Spawn")); got != supervise.StateLaunching || calls != 2 {
		t.Fatalf("after the held wake was due: state %s after %d launches, want launching after 2", got, calls)
	}
}

func TestAStartQueuedAfterARequestThatEndsTheClaimStillLaunches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		close bool
	}{
		{"issue close queued before the start", true},
		{"controller stop still owed when the start was queued", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			claims := outboxTreeStore(t, pool, issue.Tree)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			onTheClaimsStore(sup, claims, true)
			writes := &owingStore{Store: claims}
			sup.deps.Store = writes
			rt.InPod = true
			clock := &heldClock{at: time.Now()}
			sup.deps.Clock = clock
			token := mustClaimToken(t, issue.Key, claim.RoleTester)
			m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree,
				Issue: issue.Key, Role: claim.RoleTester, State: supervise.StateFailed})
			if err != nil {
				t.Fatalf("create the failed claim: %v", err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
				now: clock.Now, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
			if tc.close {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "issue_close",
					Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Reason: "closed as done"}, clock.Now()))
			} else {
				writes.owe.Store(true)
				if err := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByController, Asked: true}); err == nil {
					t.Fatal("the stop's claim write was not owed")
				}
				if got := m.Claim().State; got != supervise.StateQueued {
					t.Fatalf("after the stop: claim state %s, want queued", got)
				}
			}
			stored, found, err := claims.ReadClaim(ctx, token)
			if err != nil || !found || stored.State != supervise.StateFailed {
				t.Fatalf("before queuing the later start: stored state %s, found=%t, err=%v; want failed before the end is written",
					stored.State, found, err)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
				Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Work on it."}, clock.Now()))
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if state, launches, rows := m.Claim().State, len(rt.CallsOf("Spawn")), outboxRows(t, pool); state != supervise.StateLaunching || launches != 1 || rows != 0 {
				t.Fatalf("after the later start ran: state %s, %d launches, %d queued rows; want launching, one launch and no queued rows",
					state, launches, rows)
			}
		})
	}
}
