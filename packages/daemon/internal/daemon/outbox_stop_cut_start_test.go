package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An operator's stop of a claim whose launch an outbox start row runs cuts that launch short and
// retires the claim, and the start row finishes without launching the claim again. Its cut launch
// answers the row an error that names the stop (supervise.ErrStartStopped), which the row reads as
// a start that ends with no launch owed. Read as any other failed launch, the row would be retried
// at its backoff, find the claim retired, and relaunch it with fresh budgets: the stop would not
// hold. Before stops cut a start, a stop waited for the row's launch to end, the row finished, and
// the stop retired the claim; either way the claim stays retired and launches once. So a stop that
// cuts nothing waits for the launch, which the test then lets through, and fails only the check
// that it did not wait: the checks of the row and the relaunch hold either way.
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
		Role: claim.RoleTester, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create the queued tester: %v", err)
	}
	// The first launch waits until its context ends or the test lets it through, as a launch on a
	// pod that never finishes its setup does.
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
		stopped <- m.Handle(context.Background(), supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator, Asked: true})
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
	if got := m.Claim().State; got != supervise.StateRetired {
		t.Fatalf("after the stop the claim is %s, want retired", got)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Errorf("the start row whose launch the stop cut is left for a retry: %d rows, want 0", rows)
	}

	at.Add(int64(time.Hour))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("the outbox's next run = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got, n := m.Claim().State, len(rt.CallsOf("Spawn")); got != supervise.StateRetired || n != 1 {
		t.Fatalf("after the outbox's next run the claim is %s after %d spawns, want retired after 1: the start row the stop cut relaunched the claim it retired", got, n)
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
		Role: claim.RoleTester, State: supervise.StateQueued}, "")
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
		stopped <- m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByController, Asked: true})
	}()
	if cause := testwait.Receive(t, "the stop cutting the first launch", cut); !errors.Is(cause, supervise.ErrStartStopped) {
		t.Fatalf("launch cut by %v, want the stop's cause", cause)
	}
	// The first launch still holds the claim lock, so the later start is committed before the stop retires it.
	start.Task = "Work on the later request."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, start, now))
	letLaunchReturn()
	if err := testwait.Receive(t, "the controller stop", stopped); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := testwait.Receive(t, "the cut launch's outbox run", ran); err != nil {
		t.Fatalf("run the first start: %v", err)
	}
	if got := m.Claim().State; got != supervise.StateRetired {
		t.Fatalf("after the stop: state %s, want retired", got)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the later start: %v", err)
	}
	if got, launches := m.Claim().State, spawns.Load(); got != supervise.StateLaunching || launches != 2 {
		t.Fatalf("after the later start: state %s after %d launch attempts, want launching after 2", got, launches)
	}
}

func TestAControllersStopHoldsWhenAnOutboxLaunchWaitsOutItsFailedStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stop       bool
		owedWrites int
		state      supervise.ClaimState
		calls      int
	}{
		{"stopped", true, 0, supervise.StateRetired, 1},
		{"stopped with the retirement write owed", true, 1, supervise.StateRetired, 1},
		{"stopped while the retirement write still fails", true, 2, supervise.StateRetired, 1},
		{"not stopped", false, 0, supervise.StateLaunching, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			claimWrites := &owingStore{Store: claims}
			sup.deps.Store = claimWrites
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
			m, _, err := createPinnedForTest(t, sup, ctx, failed, "")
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
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
				Generation: 1, Phase: phase.Testing, Task: "Work on it."}, now)
			enqueueOutbox(t, pool, records, start)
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
			if tc.stop {
				oweStop := tc.owedWrites > 0
				claimWrites.owe.Store(oweStop)
				err := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByController, Asked: true})
				if (err != nil) != oweStop {
					t.Fatalf("controller stop: error %v, want write owed = %v", err, oweStop)
				}
				if oweStop {
					stored, found, readErr := claims.ReadClaim(ctx, token)
					if readErr != nil || !found || stored.State != supervise.StateLaunching {
						t.Fatalf("the failed stop write left stored state %s, found %t, error %v; want the stored launch",
							stored.State, found, readErr)
					}
				}
				if got := m.View(); got.State != supervise.StateRetired || got.WakeWaiting != nil {
					t.Fatalf("after stop: state %s, wake %+v; want retired without a wake", got.State, got.WakeWaiting)
				}
			}
			claimWrites.owe.Store(tc.owedWrites > 1)
			clock.advance(5 * time.Minute)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox before the wake is due: %v", err)
			}
			if tc.owedWrites > 1 {
				if got, rows := m.View(), outboxRows(t, pool); got.State != supervise.StateRetired || got.WakeWaiting != nil || rows != 1 {
					t.Fatalf("while the retirement write fails: state %s, wake %+v, %d outbox rows; want retired, no wake and one retry",
						got.State, got.WakeWaiting, rows)
				}
				clock.advance(5 * time.Minute)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the outbox after the store recovers: %v", err)
				}
			}
			clock.advance(wake.At.Sub(clock.Now()) - time.Nanosecond)
			if !tc.stop {
				got, calls := m.View().WakeWaiting, len(rt.CallsOf("Spawn"))
				live, _ := clock.armed(wake.At.Sub(now))
				if calls != 1 || got == nil || got.Kind != supervise.WakeLaunchHeld || !got.At.Equal(wake.At) || live != 1 {
					t.Fatalf("just before the original deadline %v: %d launches, wake %+v, %d timers at that deadline; want one launch and the original wake",
						wake.At, calls, got, live)
				}
			}
			clock.advance(time.Nanosecond)
			if fired := clock.fireKind(supervise.TimerRelaunch); fired != tc.calls-1 {
				t.Fatalf("timers fired at the original deadline: %d, want %d", fired, tc.calls-1)
			}
			if got, calls := m.Claim().State, len(rt.CallsOf("Spawn")); got != tc.state || calls != tc.calls {
				t.Fatalf("after the held wake was due: state %s after %d launches, want %s after %d", got, calls, tc.state, tc.calls)
			}
			if tc.stop {
				if rows := outboxRows(t, pool); rows != 0 {
					t.Fatalf("after the canceled start: %d outbox rows, want none", rows)
				}
				// A start queued after the stop can still inherit an earlier queue time.
				start.CreatedAt = now
				start.NextAt = clock.Now()
				enqueueOutbox(t, pool, records, start)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the new start: %v", err)
				}
				if got, calls := m.Claim().State, len(rt.CallsOf("Spawn")); got != supervise.StateLaunching || calls != 2 {
					t.Fatalf("after the new start: state %s after %d launches, want launching after 2", got, calls)
				}
			}
		})
	}
}

func TestAStopDropsAnOlderWakeWithoutRecordingAStartOrLosingANewerResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		oweStop bool
		newer   bool
	}{
		{"close the rejected wake's resume", false, false},
		{"repair the stop before recording the distinct start", true, false},
		{"keep a newer wake's resume", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			r := newRetroOutboxRig(t, []record.Issue{root})
			writes := &owingStore{Store: r.st}
			r.sup.deps.Store = writes
			m, token := r.claimOf(root, claim.RoleImplementer, supervise.StateLaunching, "")
			at := time.Now().UTC().Truncate(time.Microsecond)
			r.runner.now = func() time.Time { return at }
			resume := store.PodResume{Project: "legion", Issue: root.Key, Role: string(claim.RoleImplementer), Claim: string(token),
				Kind: pods.WakeRoleMessage, At: at}
			resumeID := recordPodWake(t, r.st, resume)
			start := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
				Generation: root.Generation, WakeKind: pods.WakeRoleMessage}
			before := m.Claim().LastStartRow
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, root.Key, start, at))
			writes.owe.Store(tc.oweStop)
			stopErr := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByController, Asked: true})
			if (stopErr != nil) != tc.oweStop || m.Claim().State != supervise.StateRetired {
				t.Fatalf("stop = %v, claim %s; want retired with write owed = %t", stopErr, m.Claim().State, tc.oweStop)
			}
			if tc.oweStop {
				stored, found, err := r.st.ReadClaim(ctx, token)
				if err != nil || !found || stored.State != supervise.StateLaunching {
					t.Fatalf("stored claim after failed stop = %s, found=%t, err=%v; want launching", stored.State, found, err)
				}
			}
			if tc.newer {
				if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := store.CloseRoleOpenResumeTx(ctx, tx, "legion", root.Key, token, at); err != nil {
						return err
					}
					var err error
					resumeID, _, err = store.RecordPodWakeTx(ctx, tx, resume)
					if err != nil {
						return err
					}
					return r.records.Enqueue(ctx, tx, mustOutboxRow(t, root.Key, start, at.Add(time.Hour)))
				}); err != nil {
					t.Fatalf("record the newer wake and its resume: %v", err)
				}
			}
			if err := r.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the obsolete wake: %v", err)
			}
			if got := m.Claim(); got.State != supervise.StateRetired || got.LastStartRow != before || r.provisioned.Load() != 0 ||
				len(r.rt.CallsOf("Resume"))+len(r.rt.CallsOf("Spawn")) != 0 {
				t.Errorf("obsolete wake: state %s, last start %d (was %d), %d provisions, %d launches; want no start or provision",
					got.State, got.LastStartRow, before, r.provisioned.Load(), len(r.rt.CallsOf("Resume"))+len(r.rt.CallsOf("Spawn")))
			}
			stored, found, readErr := r.st.ReadClaim(ctx, token)
			if readErr != nil || !found || stored.State != supervise.StateRetired || stored.LastStartRow != before {
				t.Errorf("stored claim: state %s, last start %d, found=%t, err=%v; want retired with last start %d",
					stored.State, stored.LastStartRow, found, readErr, before)
			}
			if id, _, open, err := r.st.OpenPodResume(ctx, "legion", root.Key, token); err != nil || open != tc.newer || tc.newer && id != resumeID {
				t.Errorf("after dropping the obsolete wake: resume %d open=%t err=%v; want resume %d open=%t",
					id, open, err, resumeID, tc.newer)
			}
			wantRows := 0
			if tc.newer {
				wantRows = 1
			}
			if got := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); got != wantRows {
				t.Fatalf("after dropping the obsolete wake: %d starts queued, want %d", got, wantRows)
			}
		})
	}
}

func TestAStartQueuedAfterTheRetiringRequestStillLaunches(t *testing.T) {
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
				Issue: issue.Key, Role: claim.RoleTester, State: supervise.StateFailed}, "")
			if err != nil {
				t.Fatalf("create the failed claim: %v", err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
				now: clock.Now, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
			var closeMark int64
			if tc.close {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "issue_close",
					Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Reason: "closed as done"}, clock.Now()))
				if err := pool.QueryRow(ctx, "select write_mark from outbox where issue = $1 and payload->>'op' = 'issue_close'", issue.Key).Scan(&closeMark); err != nil {
					t.Fatalf("read the queued issue close's mark: %v", err)
				}
			} else {
				writes.owe.Store(true)
				if err := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByController, Asked: true}); err == nil {
					t.Fatal("the stop's claim write was not owed")
				}
				if got := m.Claim().State; got != supervise.StateRetired {
					t.Fatalf("after the stop: claim state %s, want retired", got)
				}
			}
			stored, found, err := claims.ReadClaim(ctx, token)
			if err != nil || !found || stored.State != supervise.StateFailed {
				t.Fatalf("before queuing the later start: stored state %s, found=%t, err=%v; want failed before retirement is written",
					stored.State, found, err)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
				Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Work on it."}, clock.Now()))
			var startMark int64
			if err := pool.QueryRow(ctx, "select write_mark from outbox where issue = $1 and payload->>'op' = 'start'", issue.Key).Scan(&startMark); err != nil {
				t.Fatalf("read the later start's mark: %v", err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if state, launches, rows := m.Claim().State, len(rt.CallsOf("Spawn")), outboxRows(t, pool); state != supervise.StateLaunching || launches != 1 || rows != 0 {
				t.Fatalf("after the later start ran: state %s, %d launches, %d queued rows; want launching, one launch and no queued rows",
					state, launches, rows)
			}
			var retiredMark int64
			if err := pool.QueryRow(ctx, "select retired_at_write_mark from claims where token = $1", string(token)).Scan(&retiredMark); err != nil ||
				retiredMark <= 0 || retiredMark >= startMark || tc.close && retiredMark != closeMark {
				t.Fatalf("after the launch: retirement mark %d, close mark %d, start mark %d, err=%v; want a recorded retirement before the start",
					retiredMark, closeMark, startMark, err)
			}
		})
	}
}
