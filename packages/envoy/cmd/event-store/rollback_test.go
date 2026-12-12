//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestRestoredStreamCannotOutrunRollbackDetection(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "stable-id"}}
	if _, err = js.AddStream(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.test", []byte("original-1")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.test", []byte("original-2")); err != nil {
		t.Fatal(err)
	}
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err = testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"replacement-2", "replacement-3"} {
		if _, err = js.Publish("notifications.legion.test", []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	info, err := js.StreamInfo(streamName)
	if err != nil || info.State.LastSeq != 3 {
		t.Fatalf("restored stream last sequence = %+v, %v; want 3 above checkpoint 2", info, err)
	}
	if _, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(3, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	type key struct {
		stream string
		seq    uint64
	}
	old := "ENVOY_NOTIFICATIONS@stable-id#0"
	rows := map[key]string{{old, 1}: "original-1", {old, 2}: "original-2"}
	var gaps []map[string]any
	queries := 0
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		if query == "" {
			queries++
			for _, seq := range []uint64{1, 2} {
				hash := sha256.Sum256([]byte(rows[key{old, seq}]))
				fmt.Fprintf(w, "{\"sequence\":\"%d\",\"raw_hash\":\"%s\"}\n", seq, hex.EncodeToString(hash[:]))
			}
			return
		}
		data, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		switch query {
		case "INSERT INTO events.bus FORMAT JSONEachRow":
			dec := json.NewDecoder(bytes.NewReader(data))
			for {
				var row struct {
					Stream string `json:"stream"`
					Seq    uint64 `json:"stream_seq"`
					Raw    string `json:"raw"`
				}
				if e := dec.Decode(&row); e == io.EOF {
					break
				} else if e != nil {
					t.Error(e)
					return
				}
				rows[key{row.Stream, row.Seq}] = row.Raw
			}
		case "INSERT INTO events.gaps FORMAT JSONEachRow":
			var gap map[string]any
			if e := json.Unmarshal(data, &gap); e != nil {
				t.Error(e)
				return
			}
			gaps = append(gaps, gap)
		case "INSERT INTO events.writer_checkpoint FORMAT JSONEachRow":
		default:
			t.Errorf("unexpected insert %q", query)
		}
	}))
	defer h.Close()
	w := writer{js: js, incarnation: old, covered: 0, lastSeen: 2, clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err := w.insertAndAck(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	if queries != 1 {
		t.Errorf("hash queries = %d, want 1", queries)
	}
	if rows[key{old, 2}] != "original-2" {
		t.Errorf("old row was replaced: %q", rows[key{old, 2}])
	}
	for seq, want := range map[uint64]string{1: "original-1", 2: "replacement-2", 3: "replacement-3"} {
		if got := rows[key{"ENVOY_NOTIFICATIONS@stable-id#1", seq}]; got != want {
			t.Errorf("new epoch sequence %d = %q, want %q", seq, got, want)
		}
	}
	if len(gaps) != 1 || gaps[0]["reason"] != "stream restored; messages after last_seen unknown" {
		t.Fatalf("restore gaps = %v", gaps)
	}
}

func TestHashReadFailureLeavesBatchUnacknowledged(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("notifications.legion.test", []byte("event")); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := sub.Fetch(1, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	inserts := 0
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == "" {
			http.Error(w, "hash read failed", http.StatusServiceUnavailable)
			return
		}
		inserts++
	}))
	defer h.Close()
	writer := writer{js: js, incarnation: "ENVOY_NOTIFICATIONS@stable-id#0", clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err := writer.insertAndAck(context.Background(), messages); err == nil {
		t.Fatal("failed hash read allowed the batch")
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 1 || inserts != 0 {
		t.Fatalf("hash read failure: consumer %+v, inserts %d, error %v", info, inserts, err)
	}
}
