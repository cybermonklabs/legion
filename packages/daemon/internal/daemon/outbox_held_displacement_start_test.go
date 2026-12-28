package daemon

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOperatorsStopOfAStartWhoseDisplacementWaitsIsNotReplayedByTheOutbox(t *testing.T) {
	t.Skip("the outbox replays this start until the owed-start delta (AckedStarts, the outbox StartOwed consumer) composes onto this branch")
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
	var tries atomic.Int32
	rt.OnSpawn = func(context.Context) error {
		tries.Add(1)
		return fmt.Errorf("launch %s: displace its issue's Sandbox: %w: another role of the pod is in a turn: %w",
			token, runtime.ErrDisplacementWaits, supervise.ErrLaunchWaits)
	}
	var at atomic.Int64
	at.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, at.Load()) }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: now, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Work on it."}, now()))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("the outbox's run of the start row = %v", err)
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got, n := m.Claim().State, tries.Load(); got != supervise.StateLaunching || n != 1 {
		t.Fatalf("premise: after the start row's run the tester is %s after %d tries, want launching after the one held try", got, n)
	}

	if err := m.Handle(context.Background(), supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("stop = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got := m.Claim().State; got != supervise.StateQueued {
		t.Fatalf("premise: after the stop the tester is %s, want queued", got)
	}

	at.Add(int64(time.Hour))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("the outbox's next run = %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if got, n := m.Claim().State, tries.Load(); got != supervise.StateQueued || n != 1 {
		t.Fatalf("after the outbox ran again the tester is %s after %d tries, want queued after the one held try: the stop ended the start the row owed", got, n)
	}
}
