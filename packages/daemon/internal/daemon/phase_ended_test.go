package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// endedByTheWait is the phase-ended message the admission pass queues when it stops a parent's
// tester in the middle of testing because a Dispatch child of it is open (workflow's
// StopForChildren, dispatch://INFRA-3320 R10).
var endedByTheWait = record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
	Reason: "the admission pass stopped the tester's testing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}

// A relaunch the wake pacing parks over a process the claim still records holds no phase-ended
// row, as it holds no hook prompt (TestARelaunchParkedOverALiveProcessHoldsNoRow): the claim's live
// session can take a publish now, so the row's first attempt publishes the message to the
// stopped worker's topic. The row ends at Envoy's receipt that the live session took it.
func TestAPhaseEndedMessageToARelaunchParkedOverALiveProcessPublishesAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	parkedOverItsProcess(t, sup, "LEGION-208", claim.RoleTester)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", endedByTheWait, time.Now().Add(-time.Minute)))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("the row's first attempt: %v", err)
	}
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
	attempts, delivered := publisher.snapshot()
	if attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != endedByTheWait.Message("LEGION-208") {
		t.Fatalf("the first attempt made %d publishes and delivered %+v, want the message delivered to %s: the relaunch waits over a live session",
			attempts, delivered, topic)
	}
	sessionsTakeDelivered(t, runner, delivered, time.Now())
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left after Envoy's receipt = %d, want the row finished", left)
	}
}

// The answers of the confirmed publish route to a phase-ended message. A holder that did not
// confirm the message in time can take it on the next attempt, and a role with no live holder may
// hold a session soon: both keep the row's retry, with nothing written on the issue. The core takes
// a refusal as a recipient that cannot take the notice, so it writes the message on its issue at
// once; no agent carries it for another.
func TestAPhaseEndedMessageRetriesEveryFailureAndWaitsOutNoHolder(t *testing.T) {
	t.Parallel()
	const denial = `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_t"`
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{name: "a holder that did not confirm it", err: notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_t"}},
		{name: "no live holder", err: notify.ErrNoHolder},
		{name: "a holder that does not advertise the delivery mode", err: notify.ErrRefusedByHolder{Holder: "ses_t"}, refused: true},
		{name: "a forward the listener's grant denies", err: notify.ErrPublishDenied{Message: denial}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &outboxPublisher{err: fmt.Errorf("publish notice to the tester's topic: %w", tc.err)}
			runner, sup, pool := hookRunner(t, publisher)
			outputs := captureNoticeOutputs(t, runner)
			startedClaim(t, sup, claim.RoleTester)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", endedByTheWait, time.Now()))
			err := runner.execute(context.Background(), row)
			if tc.refused {
				if err != nil {
					t.Fatalf("the phase-ended message answered %v = %v, want the row finished on its issue", tc.err, err)
				}
				outputs.requireCount(t, "LEGION-208", 1)
				return
			}
			if !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the phase-ended message answered %v = %v, want the row waiting for its retry", tc.err, err)
			}
			outputs.requireCount(t, "LEGION-208", 0)
		})
	}
}
