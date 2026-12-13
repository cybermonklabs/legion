//go:build unix

package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func restoreStream(t *testing.T, nc *nats.Conn, js nats.JetStreamContext, snapshot testnats.StreamSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
		t.Fatal(err)
	}
}

func snapshotStream(t *testing.T, nc *nats.Conn) testnats.StreamSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// A restore replays messages already stored and reuses the sequences of messages seen after the
// snapshot, some of them seen but never stored; new messages then pass last_seen before the writer
// starts again.
func TestStreamRestoreStoresEachMessageOnce(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "restore")
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	publishAll(t, js, "notifications.legion.p.state", "original-1")
	stop := startWriter(t, url, server)
	waitUntil(t, "original-1 stored", 15*time.Second, func() bool { return tables.raws()["original-1"] == 1 && settled(js) })
	stop()
	stop = startWriter(t, url, server)
	waitUntil(t, "coverage through original-1", 15*time.Second, func() bool { return tables.checkpoint().Covered == 1 })
	snapshot := snapshotStream(t, nc)
	replica.set(false, true)
	publishAll(t, js, "notifications.legion.p.state", "unstored-2", "unstored-3")
	waitUntil(t, "an unstored message seen", 15*time.Second, func() bool { return tables.checkpoint().LastSeen >= 2 })
	stop()
	lastSeen := tables.checkpoint().LastSeen
	restoreStream(t, nc, js, snapshot)
	replica.set(false, false)
	publishAll(t, js, "notifications.legion.p.state", "new-2", "new-3", "new-4")
	startWriter(t, url, server)
	waitUntil(t, "the new messages stored", 15*time.Second, func() bool {
		raws := tables.raws()
		return raws["new-2"] == 1 && raws["new-3"] == 1 && raws["new-4"] == 1 && settled(js)
	})
	if got, want := tables.raws(), map[string]int{"original-1": 1, "new-2": 1, "new-3": 1, "new-4": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v", got, want)
	}
	if inserted := tables.insertedRows(); inserted <= 4 {
		t.Fatalf("inserted %d rows: the restored original-1 was not delivered again", inserted)
	}
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@restore", First: 2, Last: lastSeen, Reason: reasonRestored}}
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
}

func TestCaughtUpWriterRecordsNoEmptyGapAfterRestore(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "caught-up")
	publishAll(t, js, "notifications.legion.p.state", "first-1")
	snapshot := snapshotStream(t, nc)
	publishAll(t, js, "notifications.legion.p.state", "second-2")
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	stop := startWriter(t, url, server)
	waitUntil(t, "both stored", 15*time.Second, func() bool { return len(tables.raws()) == 2 && settled(js) })
	stop()
	stop = startWriter(t, url, server)
	waitUntil(t, "coverage through second-2", 15*time.Second, func() bool { return tables.checkpoint().Covered == 2 })
	stop()
	restoreStream(t, nc, js, snapshot)
	publishAll(t, js, "notifications.legion.p.state", "replacement-2")
	startWriter(t, url, server)
	waitUntil(t, "replacement-2 stored", 15*time.Second, func() bool { return tables.raws()["replacement-2"] == 1 && settled(js) })
	if got, want := tables.raws(), map[string]int{"first-1": 1, "second-2": 1, "replacement-2": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v", got, want)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none: every seen message was covered", gaps)
	}
}

// The coverage check reads the stream before any message of the restored stream is delivered.
func TestCoverageCheckSeesRestoreThatOutranLastSeen(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "outrun")
	publishAll(t, js, "notifications.legion.p.state", "seen-1")
	snapshot := snapshotStream(t, nc)
	publishAll(t, js, "notifications.legion.p.state", "seen-2")
	seen, err := js.GetMsg(streamName, 2)
	if err != nil {
		t.Fatal(err)
	}
	restoreStream(t, nc, js, snapshot)
	publishAll(t, js, "notifications.legion.p.state", "new-2", "new-3")
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	w := writer{js: js, stored: storedReader(t, testnats.URL(t)), stream: checkpointKey("outrun"), covered: 1, lastSeen: 2, lastSeenAt: seen.Time, clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
	if err := w.checkCoverage(context.Background()); !errors.Is(err, errStreamReset) {
		t.Fatalf("coverage check = %v, want %v", err, errStreamReset)
	}
	if checkpoint := tables.checkpoint(); w.lastSeen != 2 || checkpoint != (fakeCheckpoint{}) {
		t.Fatalf("last_seen moved to %d over a restore (checkpoint %+v)", w.lastSeen, checkpoint)
	}
}

func TestDeliveredMessagePublishedAfterLastSeenRecordsRestore(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "delivered")
	publishAll(t, js, "notifications.legion.p.state", "old-1")
	snapshot := snapshotStream(t, nc)
	publishAll(t, js, "notifications.legion.p.state", "old-2")
	seen, err := js.GetMsg(streamName, 2)
	if err != nil {
		t.Fatal(err)
	}
	restoreStream(t, nc, js, snapshot)
	publishAll(t, js, "notifications.legion.p.state", "new-2")
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(2, nats.MaxWait(5*time.Second))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("fetched %d: %v", len(msgs), err)
	}
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	w := writer{js: js, stream: checkpointKey("delivered"), covered: 1, lastSeen: 2, lastSeenAt: seen.Time, clickhouse: clickhouse{urls: []string{server.URL}, client: &http.Client{}}}
	if err := w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@delivered", First: 2, Last: 2, Reason: reasonRestored}}
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
	if got, want := tables.raws(), map[string]int{"old-1": 1, "new-2": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v", got, want)
	}
	if checkpoint := tables.checkpoint(); checkpoint.Covered != 0 || checkpoint.LastSeen != 2 || !w.lastSeenAt.Equal(msgTime(t, msgs[1])) {
		t.Fatalf("checkpoint = %+v, last seen at %s; want it at the restored stream's position", checkpoint, w.lastSeenAt)
	}
}

func msgTime(t *testing.T, msg *nats.Msg) time.Time {
	t.Helper()
	meta, err := msg.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	return meta.Timestamp
}
