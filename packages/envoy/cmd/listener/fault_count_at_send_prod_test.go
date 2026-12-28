//go:build !envoyharnessfault

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

func TestAnOrdinaryListenerCountsNoReceiptWithACopySent(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	newDeliveryOutcomes(met).sent(false)
	requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeRedelivered): 0})
}
