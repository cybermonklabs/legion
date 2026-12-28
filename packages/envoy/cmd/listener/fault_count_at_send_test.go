//go:build envoyharnessfault

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheCountAtSendFaultCountsAReceiptWithEachCopySent(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	newDeliveryOutcomes(met).sent(false)
	requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeRedelivered): 0})
}
