//go:build unix

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestDifferentRedeliveryBatchesDoNotShareDeduplicationToken(t *testing.T) {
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
	for range 3 {
		if _, err = js.Publish("notifications.legion.test", []byte("event")); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(3, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]bool{}
	stored := map[uint64]bool{}
	h := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") != "INSERT INTO events.bus FORMAT JSONEachRow" {
			return
		}
		token := r.URL.Query().Get("insert_deduplication_token")
		if tokens[token] {
			return
		}
		tokens[token] = true
		scanner := bufio.NewScanner(r.Body)
		for scanner.Scan() {
			var row struct {
				Seq uint64 `json:"stream_seq"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
				t.Error(err)
				return
			}
			stored[row.Seq] = true
		}
		if err := scanner.Err(); err != nil {
			t.Error(err)
		}
	}))
	defer h.Close()
	w := writer{js: js, incarnation: "ENVOY_NOTIFICATIONS@1", clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err = w.insertAndAck(context.Background(), []*nats.Msg{msgs[0], msgs[2]}); err != nil {
		t.Fatal(err)
	}
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	for _, seq := range []uint64{1, 2, 3} {
		if !stored[seq] {
			t.Errorf("sequence %d was dropped by deduplication", seq)
		}
	}
}
