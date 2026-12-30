package intake

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const unsettledIssue = "CAPTURE-3"

func handIssueNotification(t *testing.T, run consumerRun, delivered uint64) *fakeDelivery {
	t.Helper()
	delivery := newDelivery(t, dispatchConsumerName(run.spec.Project), replayIssueSubject(unsettledIssue),
		replayIssueEnvelope(t, newDispatchFeed(), unsettledIssue, 7001), 41, run.spec.Clock.Now())
	delivery.metadata.NumDelivered = delivered
	consumers := Consumers{spec: run.spec}
	if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, run, &consumerProgress{}) {
		t.Fatalf("the issue receiver passed over the notification of %s", unsettledIssue)
	}
	return delivery
}

func TestAnIssueNotificationTheWorkerCouldNotSettleReturnsLaterOnEachDeliveryAndIsGivenUpAtTheBound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)))
	run.spec.GiveUpDeliveries, run.spec.GiveUpAfter = 4, 0
	run.spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool {
		complete(errors.New("workflow of CAPTURE-3 is at revision 1, need at least 2"))
		return true
	}
	for i, want := range []time.Duration{run.spec.NakDelay, 2 * run.spec.NakDelay, 4 * run.spec.NakDelay} {
		delivered := uint64(i + 1)
		if acks, terms, naks := handIssueNotification(t, run, delivered).asked(); acks != 0 || terms != 0 || !slices.Equal(naks, []time.Duration{want}) {
			t.Fatalf("delivery %d asked %d acks, %d terms and naks %v, want one nak of %s", delivered, acks, terms, naks, want)
		}
	}
	if acks, terms, naks := handIssueNotification(t, run, 4).asked(); acks != 0 || terms != 1 || len(naks) != 0 {
		t.Fatalf("delivery 4 asked %d acks, %d terms and naks %v, want the message terminated at the bound", acks, terms, naks)
	}
	given, found := intakeRecordOf(t, pool, dispatchConsumerName(run.spec.Project), 41)
	if !found || given.GiveUpReason != record.GiveUpBound || given.Deliveries != 4 || given.EventID != DispatchEventID(7001) {
		t.Fatalf("the record = %+v (found %t), want dispatch-7001 given up at the bound on delivery 4", given, found)
	}
}

func TestAnIssueNotificationTheFullWorkerRefusedReturnsAfterTheFirstDelay(t *testing.T) {
	t.Parallel()
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelayCap = 8 * spec.NakDelay
	spec.HandoffIssue = func(context.Context, IssueHint, func(error)) bool { return false }
	run := consumerRun{spec: spec, remade: &remadeFailures{}}
	if acks, terms, naks := handIssueNotification(t, run, 4).asked(); acks != 0 || terms != 0 || !slices.Equal(naks, []time.Duration{spec.NakDelay}) {
		t.Fatalf("delivery 4 of a refused notification asked %d acks, %d terms and naks %v, want one nak of %s", acks, terms, naks, spec.NakDelay)
	}
}
