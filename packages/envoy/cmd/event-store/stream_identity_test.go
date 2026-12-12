//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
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

func TestRestoredStreamIdentityAndSequenceEpoch(t *testing.T) {
	for _, tc := range []struct {
		name               string
		snapshotBeforeLast bool
		newIdentity        bool
		previousEpoch      int
		wantStream         string
		wantReason         string
	}{
		{name: "restore without regression", wantStream: "ENVOY_NOTIFICATIONS@stable-id#0"},
		{name: "restore before last observed message", snapshotBeforeLast: true, wantStream: "ENVOY_NOTIFICATIONS@stable-id#1", wantReason: "stream restored; messages after last_seen unknown"},
		{name: "second restore advances existing epoch", snapshotBeforeLast: true, previousEpoch: 4, wantStream: "ENVOY_NOTIFICATIONS@stable-id#5", wantReason: "stream restored; messages after last_seen unknown"},
		{name: "new stream identity", newIdentity: true, wantStream: "ENVOY_NOTIFICATIONS@new-id#0", wantReason: "stream recreated; messages after last_seen unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nc := testnats.Connect(t, testnats.URL(t))
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			cfg := &nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "stable-id"}}
			before, err := js.AddStream(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = js.Publish("notifications.legion.test", []byte("first")); err != nil {
				t.Fatal(err)
			}
			if !tc.snapshotBeforeLast {
				if _, err = js.Publish("notifications.legion.test", []byte("second")); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
			if err != nil {
				t.Fatal(err)
			}
			if tc.snapshotBeforeLast {
				if _, err = js.Publish("notifications.legion.test", []byte("second")); err != nil {
					t.Fatal(err)
				}
			}
			if err = js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			if tc.newIdentity {
				cfg.Metadata[bus.StreamIDMetadataKey] = "new-id"
				if _, err = js.AddStream(cfg); err != nil {
					t.Fatal(err)
				}
			} else if err = testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
				t.Fatal(err)
			}
			after, err := js.StreamInfo(streamName)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.newIdentity && (before.Created.Equal(after.Created) || after.Config.Metadata[bus.StreamIDMetadataKey] != "stable-id") {
				t.Fatalf("restore control: before Created %s, after Created %s, metadata %v", before.Created, after.Created, after.Config.Metadata)
			}
			previous := fmt.Sprintf("ENVOY_NOTIFICATIONS@stable-id#%d", tc.previousEpoch)
			var checkpoints, gaps []map[string]any
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query().Get("query")
				if query == "" {
					fmt.Fprintf(w, "{\"stream\":%q,\"covered_through\":\"0\",\"last_seen\":\"2\",\"at_ms\":\"1\"}\n", previous)
					return
				}
				body, e := io.ReadAll(r.Body)
				if e != nil {
					t.Error(e)
					return
				}
				var row map[string]any
				if e = json.Unmarshal(body, &row); e != nil {
					t.Error(e)
					return
				}
				switch query {
				case "INSERT INTO events.writer_checkpoint FORMAT JSONEachRow":
					checkpoints = append(checkpoints, row)
				case "INSERT INTO events.gaps FORMAT JSONEachRow":
					gaps = append(gaps, row)
				default:
					t.Errorf("unexpected query %q", query)
				}
			}))
			defer h.Close()
			w := writer{js: js, incarnation: previous, lastSeen: 2, clickhouse: clickhouse{url: h.URL, client: h.Client()}}
			if changed := w.streamChanged(ctx); changed != (tc.wantReason != "") {
				t.Errorf("streamChanged = %v, want %v", changed, tc.wantReason != "")
			}
			if tc.wantReason != "" {
				if err := w.checkCoverage(ctx); !errors.Is(err, errStreamRecreated) {
					t.Errorf("coverage after stream reset = %v, want stream reset", err)
				}
			}
			if err = w.initializeCheckpoint(ctx); err != nil {
				t.Fatal(err)
			}
			if w.incarnation != tc.wantStream {
				t.Errorf("incarnation = %q, want %q", w.incarnation, tc.wantStream)
			}
			if tc.wantReason == "" {
				if len(gaps) != 0 || len(checkpoints) != 0 {
					t.Fatalf("unchanged stream wrote gaps %v or checkpoints %v", gaps, checkpoints)
				}
			} else {
				if len(gaps) != 1 || gaps[0]["stream"] != previous || gaps[0]["first_seq"] != float64(1) || gaps[0]["last_seq"] != float64(2) || gaps[0]["reason"] != tc.wantReason {
					t.Fatalf("gap = %v", gaps)
				}
				if len(checkpoints) != 1 || checkpoints[0]["stream"] != tc.wantStream || checkpoints[0]["covered_through"] != float64(0) || checkpoints[0]["last_seen"] != float64(after.State.LastSeq) {
					t.Fatalf("checkpoint = %v", checkpoints)
				}
			}
		})
	}
}

func TestStreamWithoutPersistentIdentityIsRefused(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer h.Close()
	w := writer{js: js, clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err := w.initializeCheckpoint(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("initialize without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
	w.incarnation = "ENVOY_NOTIFICATIONS@stable-id#0"
	if !w.streamChanged(context.Background()) {
		t.Fatal("missing identity did not force the writer to reinitialize")
	}
	if err := w.checkCoverage(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("coverage without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
}
