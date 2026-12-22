package daemon

import (
	"context"
	"errors"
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

// An operator's stop that lands in the backoff between two tries of a launch an outbox start row
// runs holds as one that lands in a try's start does. The backoff runs on the start's context, so
// the stop cuts it; the launch's error carries the stop's cause wherever the cut lands
// (supervise.ErrStartStopped), so the row finishes rather than being retried over the claim the
// stop retired. A cause carried only from a try's start would leave this cut a plain context
// error, and the row's retry would launch the retired claim again with fresh budgets.
func TestAnOperatorsStopInTheBackoffBetweenTriesHoldsWhenTheOutboxRunsAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Clock = supervise.RealClock{}
	sup.deps.Timeouts.LaunchBackoff = time.Minute
	sup.deps.Limits.LaunchFailures = 3
	rt.InPod = true
	token := mustClaimToken(t, issue.Key, claim.RoleTester)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create the queued tester: %v", err)
	}
	// The first try is refused, so the launch backs off before its second.
	failed := make(chan struct{})
	var spawns atomic.Int32
	rt.OnSpawn = func(context.Context) error {
		if spawns.Add(1) == 1 {
			close(failed)
			return errors.New("the runtime refuses this launch")
		}
		return nil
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
	case <-failed:
	case <-time.After(30 * time.Second):
		t.Fatal("the start row's first try never reached the runtime")
	}
	// The launch now waits out its backoff of half to all of LaunchBackoff before its second try.
	time.Sleep(2 * time.Second)
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	stopped := make(chan error, 1)
	go func() {
		stopped <- m.Handle(context.Background(), supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator, Asked: true})
	}()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop = %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the stop waited behind the backoff, want it to cut the start")
	}
	if err := testwait.Receive(t, "the outbox's run of the start row", ran); err != nil {
		t.Fatalf("the outbox's run of the start row = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got := m.Claim().State; got != supervise.StateRetired {
		t.Fatalf("after the stop the claim is %s, want retired", got)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Errorf("the start row whose backoff the stop cut is left for a retry: %d rows, want 0", rows)
	}

	at.Add(int64(time.Hour))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("the outbox's next run = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got, n := m.Claim().State, len(rt.CallsOf("Spawn")); got != supervise.StateRetired || n != 1 {
		t.Fatalf("after the outbox's next run the claim is %s after %d spawns, want retired after 1: the start row the stop cut relaunched the claim it retired", got, n)
	}
}
