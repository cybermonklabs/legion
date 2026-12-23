package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ciStateBucket binds the listener's CI state bucket on the test's NATS at natsURL.
func ciStateBucket(t *testing.T, natsURL string) natsgo.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	bucket, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	return bucket
}

// makeCIStateBucket makes envoy_ci_state on the test's NATS, as `envoy-infra buckets` makes it for
// a deployment, here through a fixture's connection (bustest.Connect), on which the listener's own
// store creates it.
func makeCIStateBucket(t *testing.T, natsURL string) *cistore.Store {
	t.Helper()
	conn := bustest.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	return listenertest.OpenCIStore(t, conn, cistore.WithTTL(time.Hour), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
}
