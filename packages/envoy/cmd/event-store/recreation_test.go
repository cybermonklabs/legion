//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestRecreatedStreamRecordsOldUnreadRange(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	config := &nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "original"}}
	old, err := js.AddStream(config)
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint struct {
		Stream  string `json:"stream"`
		Covered uint64 `json:"covered_through"`
		Last    uint64 `json:"last_seen"`
		At      string `json:"at"`
	}
	var gap struct {
		Stream string `json:"stream"`
		First  uint64 `json:"first_seq"`
		Last   uint64 `json:"last_seq"`
		Reason string `json:"reason"`
	}
	h := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if q == "" {
			if checkpoint.Stream != "" {
				parsed, e := time.Parse("2006-01-02 15:04:05.000", checkpoint.At)
				if e != nil {
					t.Error(e)
					return
				}
				fmt.Fprintf(rw, "{\"stream\":%q,\"covered_through\":\"%d\",\"last_seen\":\"%d\",\"at_ms\":\"%d\"}\n", checkpoint.Stream, checkpoint.Covered, checkpoint.Last, parsed.UnixMilli())
			}
			return
		}
		b, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		switch {
		case strings.Contains(q, "events.writer_checkpoint"):
			e = json.Unmarshal(b, &checkpoint)
		case strings.Contains(q, "events.gaps"):
			e = json.Unmarshal(b, &gap)
		default:
			t.Errorf("unexpected query %q", q)
		}
		if e != nil {
			t.Error(e)
		}
	}))
	defer h.Close()
	w := writer{js: js, clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err = w.initializeCheckpoint(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err = js.Publish("notifications.legion.test", []byte("unread")); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.checkCoverage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Last != 3 || checkpoint.Covered != 0 {
		t.Fatalf("old checkpoint %+v", checkpoint)
	}
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	config.Metadata[bus.StreamIDMetadataKey] = "replacement"
	replacement, err := js.AddStream(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.initializeCheckpoint(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gap.Stream != streamIncarnation(old) || gap.First != 1 || gap.Last != 3 || gap.Reason != "stream recreated; messages after last_seen unknown" {
		t.Fatalf("recreation gap %+v", gap)
	}
	if checkpoint.Stream != streamIncarnation(replacement) || checkpoint.Covered != 0 {
		t.Fatalf("replacement checkpoint %+v", checkpoint)
	}
}
