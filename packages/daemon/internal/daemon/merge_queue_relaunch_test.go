package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func retriedIntoAFreshSession(t *testing.T, runner *outbox, machine *supervise.Machine) {
	t.Helper()
	failed := machine.Claim()
	runner.supervisor.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session",
		failed.Token, runtime.ErrSessionFileMissing)})
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the %s: %v", failed.Role, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if launching := machine.Claim(); launching.State != supervise.StateLaunching || launching.Generation != 2 || launching.Session != "" {
		t.Fatalf("after the retry the %s is %s at launch %d recording session %q, want launch 2 launching a fresh session",
			failed.Role, launching.State, launching.Generation, launching.Session)
	}
}

func freshSessionTold(t *testing.T, runner *outbox, publisher *holderPublisher, machine *supervise.Machine, fresh, want string) int {
	t.Helper()
	token := machine.Claim().Token
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: 2},
		supervise.RequestRegister{Claim: token, Generation: 2, Session: fresh, SessionFile: t.TempDir() + "/fresh.jsonl"},
		supervise.RequestReady{Claim: token, Generation: 2, Session: fresh},
	} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("bring up the %s's launch 2: handle %T: %v", machine.Claim().Role, ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	drainAt(t, runner, 10*time.Minute, "an attempt while the old session still holds the role")
	publisher.holdBy(func() string { return fresh })
	drainAt(t, runner, 20*time.Minute, "an attempt once the fresh session holds the role")
	drainAt(t, runner, 30*time.Minute, "a later attempt")
	_, delivered := publisher.snapshot()
	told := 0
	for _, published := range delivered {
		if strings.HasPrefix(published.message, want+"\n\n") && published.holder == fresh {
			told++
		}
	}
	return told
}

func TestARemovalReachesTheFreshSessionOfTheMergersLaunchWhileTheOldSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := pullRequestDeliveryRunnerAt(t, publisher, phase.Merging, workflow.PhaseStatus(phase.Merging))
	runner.dispatch = positionalDequeueDispatch{Client: runner.dispatch, project: "LEGION"}
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	seedEntryRun(t, pool, "LEGION-208", claim.RoleMerger, record.RunEntry{Entry: 1}, time.Time{})
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed,
		Failure: "deaths with work outstanding ran out", Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"})
	if err != nil {
		t.Fatalf("create the failed merger's claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	removal := record.MergeQueueRemoval{Event: mergeWakeEvent, Repo: "acme/widgets", Number: 86, Head: "sha-1"}
	publisher.holdBy(func() string { return "ses-merger" })
	retriedIntoAFreshSession(t, runner, machine)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", removal, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the removal's attempt while launch 2 comes up")
	want := removal.Message("LEGION-208", "acme/widgets")
	if told := freshSessionTold(t, runner, publisher, machine, "ses-fresh-merger", want); told != 1 {
		_, delivered := publisher.snapshot()
		t.Errorf("the fresh session of the merger's launch 2 was told the removal %d times (every delivery: %+v), want once", told, delivered)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeQueueRemoval); rows != 0 {
		t.Errorf("the outbox holds %d merge-queue removal rows of LEGION-208, want none", rows)
	}
}
