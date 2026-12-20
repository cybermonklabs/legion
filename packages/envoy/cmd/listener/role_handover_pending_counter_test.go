package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

// countHandoversPending has cfg count the handover passes that hold (handoversPending) on met, as
// main.go registers that counter (newHandoversPending), so a row reads the series from /metrics as
// an operator does, at 0 from the listener's start.
func countHandoversPending(cfg *listenerDeliveryHandlerConfig, met *metrics.Registry) {
	cfg.handoversPending = newHandoversPending(met)
}

// handoversPendingOn is listener's count of handover passes that held (handoverPendingMetric), as
// its /metrics renders it, or -1 where it serves no such series.
func handoversPendingOn(t *testing.T, listener listenerDeliveryHarness) int64 {
	t.Helper()
	return counterValue(t, metricsBody(t, listener), handoverPendingMetric)
}
