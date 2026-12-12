//go:build unix

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestFetchedSequenceIsCheckpointedBeforeInsert(t *testing.T) {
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
	if _, err = js.Publish("notifications.legion.test", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var last uint64
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == "" {
			return
		}
		if r.URL.Query().Get("query") == "INSERT INTO events.writer_checkpoint FORMAT JSONEachRow" {
			var row struct {
				Last uint64 `json:"last_seen"`
			}
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &row); err != nil {
				t.Error(err)
			}
			last = row.Last
			return
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer h.Close()
	w := writer{js: js, incarnation: "ENVOY_NOTIFICATIONS@1", clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err = w.insertAndAck(context.Background(), msgs); err == nil {
		t.Fatal("expected insert failure")
	}
	if last != 1 || w.lastSeen != 1 {
		t.Fatalf("checkpoint last_seen=%d, memory=%d; want 1", last, w.lastSeen)
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 1 {
		t.Fatalf("batch was acknowledged: %+v %v", info, err)
	}
}
