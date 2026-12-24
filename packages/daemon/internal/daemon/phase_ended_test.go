package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var endedByTheWait = record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
	Reason: "the admission pass stopped the tester's testing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}

var endedTheImplementersPhase = record.PhaseEnded{Role: claim.RoleImplementer, From: phase.Implementing, To: phase.AwaitingChildren,
	Reason: "the admission pass stopped the implementer's implementing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}

func TestAPhaseEndedMessageForAReleasedPodIsKeptForItsWokenSession(t *testing.T) {
	t.Parallel()
	keptAcrossTheWake(t, endedByTheWait, claim.RoleTester, endedByTheWait.Message("LEGION-208"))
}

func TestAPhaseEndedMessageWaitsOutTheParkedWakeOfItsReleasedPod(t *testing.T) {
	t.Parallel()
	keptAfterTheParkedWake(t, endedByTheWait, claim.RoleTester, endedByTheWait.Message("LEGION-208"))
}

func TestAPhaseEndedMessageFollowsAnOperatorsResumeOfItsParkedWakeWithinTheBound(t *testing.T) {
	t.Parallel()
	keptAfterAnOperatorsResume(t, endedByTheWait, claim.RoleTester, endedByTheWait.Message("LEGION-208"))
}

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
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the row finished by its first attempt", left)
	}
}

// A holder that did not confirm the message in time is a failure the ordinary retry can pass: it
// can take the message on the next attempt. A holder that does not advertise the delivery mode and
// a forward the listener's own NATS grant denies are answers the listener gives the message
// however often it is sent (notify.FinalRefusal, carried on the 403 as notify.ErrPublishRefused): the row
// ends with no retry. A role with no live holder is a wait while the hour after the row was made
// runs (publishKeptToRole), since a listener that refuses to keep a publish naming no source
// session keeps nothing for it.
func TestAPhaseEndedMessageRetriesAnUnconfirmedDeliveryEndsFinalRefusalsAndWaitsOutNoHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", endedByTheWait, time.Now()))
	row.CreatedAt = time.Now()
	publisher := &outboxPublisher{}
	runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	const denial = `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_t"`
	for _, tc := range []struct {
		name  string
		err   error
		final bool
	}{
		{name: "a holder that did not confirm it", err: notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_t"}},
		{name: "a holder that does not advertise the delivery mode", final: true,
			err: fmt.Errorf("%w (%w)", notify.ErrRefusedByHolder{Holder: "ses_t"}, notify.ErrPublishRefused{Status: http.StatusForbidden, Code: "capability"})},
		{name: "a forward the listener's grant denies", final: true,
			err: fmt.Errorf("%w (%w)", notify.ErrPublishDenied{Message: denial}, notify.ErrPublishRefused{Status: http.StatusForbidden})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher.err = fmt.Errorf("publish notice to the tester's topic: %w", tc.err)
			err := runner.execute(ctx, row)
			if tc.final {
				if !permanentRefusal(row, err) {
					t.Fatalf("the phase-ended message answered %v = %v, want its final answer, which ends the row at its settle: the listener refuses it however often it is sent", tc.err, err)
				}
				return
			}
			if err == nil || !errors.Is(err, tc.err) {
				t.Fatalf("the phase-ended message answered %v = %v, want the answer as a failure, retried", tc.err, err)
			}
		})
	}
	publisher.err = fmt.Errorf("publish notice to the tester's topic: %w: no holder", notify.ErrNoHolder)
	if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, notify.ErrNoHolder) {
		t.Fatalf("the phase-ended message no session holds, inside the hour = %v, want a wait on the no-holder answer", err)
	}
}
