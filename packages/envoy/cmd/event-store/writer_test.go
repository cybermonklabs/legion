//go:build unix

package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

// fetchAll publishes payloads on a Legion subject and fetches them through the writer's durable.
func fetchAll(t *testing.T, js nats.JetStreamContext, payloads ...string) []*nats.Msg {
	t.Helper()
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	publishAll(t, js, "notifications.legion.p.state", payloads...)
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(len(payloads), nats.MaxWait(5*time.Second))
	if err != nil || len(msgs) != len(payloads) {
		t.Fatalf("fetched %d of %d: %v", len(msgs), len(payloads), err)
	}
	return msgs
}

// identifyReplicas reads each address's replica as setup does first, for a test that sets the
// writer's checkpoint itself and runs no setup: every coverage row names the serving replica's
// macro, which only that read gives.
func identifyReplicas(t *testing.T, w *writer) {
	t.Helper()
	if err := w.clickhouse.identifyAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w.clickhouse.choose(); err != nil {
		t.Fatal(err)
	}
}

func TestInsertFailureLeavesBatchUnacknowledged(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "insert")
	msgs := fetchAll(t, js, "hello")
	replica := newFakeCluster(t).replica("first")
	replica.set(false, true)
	w := stepWriter(t, js, url, replica)
	identifyReplicas(t, &w)
	w.stream = checkpointKey("insert")
	if err = w.insertAndAck(context.Background(), msgs); err == nil {
		t.Fatal("failed insert was accepted")
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 1 {
		t.Fatalf("uninserted batch must remain pending: %+v %v", info, err)
	}
	replica.set(false, false)
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	info, err = js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 0 || replica.raws()["hello"] != 1 {
		t.Fatalf("inserted batch must be stored and acknowledged: %+v %v %v", info, err, replica.raws())
	}
}
