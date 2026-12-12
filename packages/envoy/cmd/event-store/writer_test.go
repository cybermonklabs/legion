//go:build unix

package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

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

func TestInsertFailureLeavesBatchUnacknowledged(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "insert")
	msgs := fetchAll(t, js, "hello")
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	replica.set(false, true)
	w := writer{js: js, stream: checkpointKey("insert"), clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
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
	if err != nil || info.NumAckPending != 0 || tables.raws()["hello"] != 1 {
		t.Fatalf("inserted batch must be stored and acknowledged: %+v %v %v", info, err, tables.raws())
	}
}

func TestRetryAcknowledgesRestOfPartiallyAcknowledgedBatch(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "partial")
	msgs := fetchAll(t, js, "first", "second")
	if err = msgs[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	_, server := serveReplica(t, newFakeTables())
	w := writer{js: js, stream: checkpointKey("partial"), clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 0 {
		t.Fatalf("pending after retry: %+v %v", info, err)
	}
}

// Two redeliveries of different messages never share a token, while an exact retry does.
func TestInsertTokenNamesTheBatchsMessages(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "token")
	msgs := fetchAll(t, js, "event", "event", "event")
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	w := writer{js: js, stream: checkpointKey("token"), clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
	if err = w.insertAndAck(context.Background(), []*nats.Msg{msgs[0], msgs[2]}); err != nil {
		t.Fatal(err)
	}
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	if got := tables.raws()["event"]; got != 3 {
		t.Fatalf("stored %d of the three messages", got)
	}
	inserted := tables.insertedRows()
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	if again := tables.insertedRows(); again != inserted {
		t.Fatalf("an exact retry inserted %d more rows", again-inserted)
	}
}
