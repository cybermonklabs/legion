package intake

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func returnedIssueNotification(t *testing.T, spec ConsumerSpec, delivered uint64) []time.Duration {
	t.Helper()
	const key = "CAPTURE-3"
	delivery := newDelivery(t, dispatchConsumerName(spec.Project), replayIssueSubject(key), replayIssueEnvelope(t, newDispatchFeed(), key, 7001), 1,
		spec.Clock.Now())
	delivery.metadata.NumDelivered = delivered
	consumers := Consumers{spec: spec}
	if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, consumerRun{spec: spec, remade: &remadeFailures{}}, &consumerProgress{}) {
		t.Fatalf("the issue receiver passed over the notification of %s", key)
	}
	acks, terms, naks := delivery.asked()
	if acks != 0 || terms != 0 {
		t.Fatalf("delivery %d asked %d acks and %d terms, want only a nak", delivered, acks, terms)
	}
	return naks
}

func TestAnIssueNotificationTheWorkerCouldNotSettleReturnsLaterOnEachDeliveryUpToTheCap(t *testing.T) {
	t.Parallel()
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelayCap = 8 * spec.NakDelay
	spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool {
		complete(errors.New("workflow of CAPTURE-3 is at revision 1, need at least 2"))
		return true
	}
	for _, tc := range []struct {
		delivered uint64
		want      time.Duration
	}{{1, spec.NakDelay}, {2, 2 * spec.NakDelay}, {4, 8 * spec.NakDelay}, {9, spec.NakDelayCap}} {
		if naks := returnedIssueNotification(t, spec, tc.delivered); !slices.Equal(naks, []time.Duration{tc.want}) {
			t.Errorf("delivery %d asked naks %v, want one of %s", tc.delivered, naks, tc.want)
		}
	}
}

func TestAnIssueNotificationTheFullWorkerRefusedReturnsAfterTheFirstDelay(t *testing.T) {
	t.Parallel()
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelayCap = 8 * spec.NakDelay
	spec.HandoffIssue = func(context.Context, IssueHint, func(error)) bool { return false }
	if naks := returnedIssueNotification(t, spec, 4); !slices.Equal(naks, []time.Duration{spec.NakDelay}) {
		t.Fatalf("delivery 4 of a refused notification asked naks %v, want one of %s", naks, spec.NakDelay)
	}
}
