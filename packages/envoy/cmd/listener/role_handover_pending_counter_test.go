package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func countHandoversPending(cfg *listenerDeliveryHandlerConfig, met *metrics.Registry) {
	cfg.handoversPending = newHandoversPending(met)
}

func handoversPendingOn(t *testing.T, listener listenerDeliveryHarness) int64 {
	t.Helper()
	return counterValue(t, metricsBody(t, listener), handoverPendingMetric)
}
