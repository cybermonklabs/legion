//go:build unix

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func TestInsertFailureLeavesBatchUnacknowledged(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddConsumer("ENVOY_NOTIFICATIONS", &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.Publish("notifications.legion.test", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind("ENVOY_NOTIFICATIONS", "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	fail := true
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == "" {
			return
		}
		if r.URL.Query().Get("query") == "INSERT INTO events.writer_checkpoint FORMAT JSONEachRow" {
			return
		}
		if fail {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if !strings.Contains(r.URL.RawQuery, "ENVOY_NOTIFICATIONS%401%3A1-1") {
			t.Errorf("dedupe token: %s", r.URL.RawQuery)
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"raw":"hello"`) {
			t.Errorf("row: %q", body)
		}
	}))
	defer h.Close()
	w := writer{js: js, incarnation: "ENVOY_NOTIFICATIONS@1", clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err = w.insertAndAck(context.Background(), msgs); err == nil {
		t.Fatal("failed insert was accepted")
	}
	info, err := js.ConsumerInfo("ENVOY_NOTIFICATIONS", "event-store")
	if err != nil || info.NumAckPending != 1 {
		t.Fatalf("uninserted batch must remain pending: %+v %v", info, err)
	}
	fail = false
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	info, err = js.ConsumerInfo("ENVOY_NOTIFICATIONS", "event-store")
	if err != nil || info.NumAckPending != 0 {
		t.Fatalf("inserted batch must be acknowledged: %+v %v", info, err)
	}
}

func TestExistingConsumerWithoutCheckpointDoesNotAssumeNoLoss(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "existing"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer h.Close()
	w := writer{js: js, clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err := w.initializeCheckpoint(context.Background()); err == nil {
		t.Fatal("an existing consumer with no checkpoint must not assume its past is covered")
	}
}

func TestRetryAcknowledgesRestOfPartiallyAcknowledgedBatch(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = js.Publish("notifications.legion.test", []byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(2, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err = msgs[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer h.Close()
	w := writer{js: js, incarnation: "ENVOY_NOTIFICATIONS@1", clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 0 {
		t.Fatalf("pending after retry: %+v %v", info, err)
	}
}
