package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The count_at_send fault is in the build with the tag envoyharnessfault and in no other: one copy a
// relay sends counts sent in every build, and received beside it only in the fault build.
func TestTheCountAtSendFaultIsBuiltOnlyUnderItsTag(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	o := newDeliveryOutcomes(met)
	o.sent(countedDelivery{streamSeq: 1, subject: "notifications.agent.s", session: "s"}, false)

	wantReceived := 0.0
	if faultCountAtSendEnabled {
		wantReceived = 1
	}
	if got := seriesValue(t, met, outcomeSeries(outcomeSent)); got != 1 {
		t.Errorf("%s = %g after one copy sent, want 1 (fault build: %t)", outcomeSeries(outcomeSent), got, faultCountAtSendEnabled)
	}
	if got := seriesValue(t, met, outcomeSeries(outcomeReceived)); got != wantReceived {
		t.Errorf("%s = %g after one copy sent and no receipt, want %g (fault build: %t)", outcomeSeries(outcomeReceived), got, wantReceived, faultCountAtSendEnabled)
	}
	if got := seriesValue(t, met, outcomeSeries(outcomeRedelivered)); got != 0 {
		t.Errorf("%s = %g after a first send, want 0", outcomeSeries(outcomeRedelivered), got)
	}
}
