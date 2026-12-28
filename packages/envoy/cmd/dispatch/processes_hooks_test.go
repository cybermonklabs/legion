//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

const fleetBuildC1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"

func stampedDispatchFixture(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildStamped(t, "envoy-dispatch-c1", fleetBuildC1, serverTag)
}

func newRollingPair(t *testing.T, binary string) *dispatchPair {
	t.Helper()
	pair := newPair(t)
	pair.binary = binary
	_, js := streamCheckBus(t, pair.nats)
	durable := bus.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("provision the GitHub rate reader's durable: %v", err)
	}
	return pair
}

const earlierBuildStamp = "1149114911491149114911491149114911491149"
