package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
