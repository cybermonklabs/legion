package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func ciStateBucket(t *testing.T, natsURL string) natsgo.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	bucket, err := js.KeyValue(cievidence.BucketName)
	if err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	return bucket
}

func makeCIStateBucket(t *testing.T, natsURL string) *cirecordtest.Store {
	t.Helper()
	conn := envoybustest.ConnectFixture(t, natsURL)
	t.Cleanup(conn.Close)
	return cirecordtest.OpenStore(t, conn, cirecordtest.WithTTL(time.Hour), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
}
