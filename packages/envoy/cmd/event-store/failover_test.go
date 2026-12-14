//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The next replica holds none of the first one's rows yet, so the writer must read its checkpoint
// from the replica it fails over to and read back what the durable passed.
func TestWriterFailsOverToTheNextReplica(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "failover")
	firstTables, nextTables := newFakeTables(), newFakeTables()
	first, firstServer := serveReplica(t, firstTables)
	next, nextServer := serveReplica(t, nextTables)
	startWriter(t, url, firstServer, nextServer)
	publishAll(t, js, "notifications.legion.p.state", "before-failover")
	waitUntil(t, "before-failover stored on the first replica", 15*time.Second, func() bool { return firstTables.raws()["before-failover"] == 1 && settled(js) })
	first.set(true, false)
	publishAll(t, js, "notifications.legion.p.state", "after-failover")
	waitUntil(t, "after-failover stored on the next replica", 30*time.Second, func() bool { return nextTables.raws()["after-failover"] == 1 })
	if got := nextTables.raws(); got["before-failover"] != 1 || len(got) != 2 {
		t.Fatalf("next replica rows = %v, want both messages once", got)
	}
	if next.checkpointReads() == 0 {
		t.Fatal("the writer did not read its checkpoint from the replica it failed over to")
	}
	if got := firstTables.raws(); got["after-failover"] != 0 {
		t.Fatalf("first replica rows = %v while it was down", got)
	}
}

// The writer sees unstored-2, writes its checkpoint to the first replica and fails over to the
// second, which lags at the checkpoint before it. The stream is then recreated, or restored below
// unstored-2. The second replica's older row must not hide what the writer saw: unstored-2 leaves a
// gap row.
func TestFailoverToALaggingReplicaKeepsTheResetGap(t *testing.T) {
	for _, reason := range []string{reasonRecreated, reasonRestored} {
		t.Run(reason, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "lagging")
			written, lagging := newFakeTables(), newFakeTables()
			first, firstServer := serveReplica(t, written)
			_, secondServer := serveReplica(t, lagging)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL, secondServer.URL}, client: firstServer.Client()}}
			ctx := context.Background()
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
			if err != nil {
				t.Fatal(err)
			}
			fetch := func() []*nats.Msg {
				t.Helper()
				msgs, err := sub.Fetch(1, nats.MaxWait(5*time.Second))
				if err != nil {
					t.Fatal(err)
				}
				return msgs
			}
			publishAll(t, js, "notifications.legion.p.state", "stored-1")
			if err := w.insertAndAck(ctx, fetch()); err != nil {
				t.Fatal(err)
			}
			if err := w.checkCoverage(ctx); err != nil {
				t.Fatal(err)
			}
			lagging.restore(written)
			first.set(false, true)
			publishAll(t, js, "notifications.legion.p.state", "unstored-2")
			if err := w.insertAndAck(ctx, fetch()); err == nil {
				t.Fatal("the first replica took the insert it refuses")
			}
			if got, behind := written.checkpoint(), lagging.checkpoint(); got.Covered != 1 || got.LastSeen != 2 || behind.LastSeen != 1 || w.clickhouse.current != 1 {
				t.Fatalf("checkpoints %+v written and %+v lagging, writer on replica %d; want 1/2, a lagging 1/1 and replica 1: the case judges nothing", got, behind, w.clickhouse.current)
			}
			if err := js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			id := "lagging"
			if reason == reasonRecreated {
				id = "lagging-replacement"
			}
			notificationStream(t, js, id)
			publishAll(t, js, "notifications.legion.p.state", "after-reset-1")
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			want := []fakeGap{{Stream: checkpointKey("lagging"), First: 2, Last: 2, Reason: reason}}
			if got := lagging.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the replica the writer failed over to = %v, want %v: unstored-2 lost with no gap", got, want)
			}
		})
	}
}

// A writer saw unstored-2 and wrote its checkpoint to one replica only, then stopped. The stream is
// recreated, and a new writer starts on the other replica, which lags at the checkpoint before
// unstored-2. It holds no checkpoint of its own; the newer row of the replica it does not write must
// still leave unstored-2 a gap row. With that replica down, it still starts.
func TestStartTakesLastSeenFromEveryReplica(t *testing.T) {
	for _, otherDown := range []bool{false, true} {
		t.Run(fmt.Sprintf("other replica down=%t", otherDown), func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "cold")
			written, lagging := newFakeTables(), newFakeTables()
			other, otherServer := serveReplica(t, written)
			_, startServer := serveReplica(t, lagging)
			ctx := context.Background()
			stopped := stepWriter(t, js, url, otherServer)
			if err := stopped.setup(ctx); err != nil {
				t.Fatal(err)
			}
			sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
			if err != nil {
				t.Fatal(err)
			}
			for _, payload := range []string{"stored-1", "unstored-2"} {
				publishAll(t, js, "notifications.legion.p.state", payload)
				msgs, err := sub.Fetch(1, nats.MaxWait(5*time.Second))
				if err != nil {
					t.Fatal(err)
				}
				if payload == "unstored-2" {
					lagging.restore(written)
					other.set(false, true)
					if err := stopped.insertAndAck(ctx, msgs); err == nil {
						t.Fatal("the replica took the insert it refuses")
					}
					break
				}
				if err := stopped.insertAndAck(ctx, msgs); err != nil {
					t.Fatal(err)
				}
				if err := stopped.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if got, behind := written.checkpoint(), lagging.checkpoint(); got.Covered != 1 || got.LastSeen != 2 || behind.Covered != 1 || behind.LastSeen != 1 {
				t.Fatalf("checkpoints %+v and lagging %+v, want 1/2 and 1/1: the case judges nothing", got, behind)
			}
			if err := js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "cold-replacement")
			other.set(otherDown, false)
			started := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{startServer.URL, otherServer.URL}, client: startServer.Client()}}
			if err := started.setup(ctx); err != nil {
				t.Fatal(err)
			}
			if got := lagging.checkpoint().Stream; got != checkpointKey("cold-replacement") {
				t.Fatalf("the started writer's checkpoint is of %q, want the recreated stream's", got)
			}
			if otherDown {
				return
			}
			want := []fakeGap{{Stream: checkpointKey("cold"), First: 2, Last: 2, Reason: reasonRecreated}}
			if got := lagging.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the replica the new writer writes = %v, want %v: unstored-2 lost with no gap", got, want)
			}
		})
	}
}

// The second replica lags by a whole stream: it still holds stream A's checkpoint, while the writer
// recreated the stream as B, saw B's unstored-2 and wrote B's checkpoint to the first replica only.
// The stream is then recreated again, as C. Whether the writer fails over to the second replica or a
// new writer starts there, A's older row must not hide B: unstored-2 leaves a gap row. The second
// replica vouches for no coverage of B, so the potential gap starts at B's first sequence.
func TestReplicaAStreamBehindKeepsTheResetGap(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%t", restarted), func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			written, lagging := newFakeTables(), newFakeTables()
			first, firstServer := serveReplica(t, written)
			_, secondServer := serveReplica(t, lagging)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL}, client: firstServer.Client()}}
			if !restarted {
				w.clickhouse.urls = append(w.clickhouse.urls, secondServer.URL)
			}
			ctx := context.Background()
			// storeOn recreates the stream as id and stores and covers payload through the writer.
			storeOn := func(id, payload string) {
				t.Helper()
				if err := js.DeleteStream(streamName); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
					t.Fatal(err)
				}
				notificationStream(t, js, id)
				publishAll(t, js, "notifications.legion.p.state", payload)
				if err := w.setup(ctx); err != nil {
					t.Fatal(err)
				}
				if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
					t.Fatal(err)
				}
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			storeOn("A", "A-stored-1")
			lagging.restore(written)
			storeOn("B", "B-stored-1")
			first.set(false, true)
			publishAll(t, js, "notifications.legion.p.state", "B-unstored-2")
			if err := w.insertAndAck(ctx, fetchOne(t, js)); err == nil {
				t.Fatal("the first replica took the insert it refuses")
			}
			if got, behind := written.checkpoint(), lagging.checkpoint(); got.Stream != checkpointKey("B") || got.Covered != 1 || got.LastSeen != 2 || behind.Stream != checkpointKey("A") {
				t.Fatalf("checkpoints %+v and lagging %+v, want B 1/2 and A: the case judges nothing", got, behind)
			}
			if err := js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "C")
			publishAll(t, js, "notifications.legion.p.state", "C-new-1")
			if restarted {
				w = writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{secondServer.URL, firstServer.URL}, client: secondServer.Client()}}
			}
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			want := []fakeGap{{Stream: checkpointKey("B"), First: 1, Last: 2, Reason: reasonRecreated}}
			if got := lagging.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the second replica = %v, want %v: B-unstored-2 lost with no gap; checkpoint %+v", got, want, lagging.checkpoint())
			}
		})
	}
}

// fetchOne fetches one message through the writer's durable.
func fetchOne(t *testing.T, js nats.JetStreamContext) []*nats.Msg {
	t.Helper()
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	msgs, err := sub.Fetch(1, nats.MaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func TestRecreatedStreamRecordsTheOldStreamsUncoveredRange(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "original")
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	stop := startWriter(t, url, server)
	waitUntil(t, "the first checkpoint", 15*time.Second, func() bool { return tables.checkpoint().Stream != "" && settled(js) })
	replica.set(false, true)
	publishAll(t, js, "notifications.legion.p.state", "unstored-1", "unstored-2", "unstored-3")
	waitUntil(t, "an unstored message seen", 15*time.Second, func() bool { return tables.checkpoint().LastSeen >= 1 })
	stop()
	lastSeen := tables.checkpoint().LastSeen
	if err := js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "replacement")
	replica.set(false, false)
	publishAll(t, js, "notifications.legion.p.state", "replacement-1")
	startWriter(t, url, server)
	waitUntil(t, "replacement-1 stored", 15*time.Second, func() bool { return tables.raws()["replacement-1"] == 1 })
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@original", First: 1, Last: lastSeen, Reason: reasonRecreated}}
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
	if got := tables.checkpoint().Stream; got != "ENVOY_NOTIFICATIONS@replacement" {
		t.Fatalf("checkpoint stream = %q, want the replacement's", got)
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
	w := writer{js: js, clickhouse: clickhouse{urls: []string{h.URL}, client: h.Client()}}
	if err := w.setup(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("setup without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
	w.stream = checkpointKey("stable-id")
	if err := w.checkCoverage(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("coverage without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
}
