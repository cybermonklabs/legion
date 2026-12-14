//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A ClickHouse restore takes the rows and the checkpoint back to the backup, while the durable keeps
// its acknowledgement floor and never delivers those messages again.
func TestStoreRestoredBehindTheDurableIsReadBack(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "readback")
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	publishAll(t, js, "notifications.legion.p.state", "kept-1")
	stop := startWriter(t, url, replica)
	waitUntil(t, "kept-1 stored", 15*time.Second, func() bool { return tables.raws()["kept-1"] == 1 && settled(js) })
	stop()
	stop = startWriter(t, url, replica)
	waitUntil(t, "coverage through kept-1", 15*time.Second, func() bool { return tables.checkpoint().Covered == 1 })
	backup := tables.copy()
	publishAll(t, js, "notifications.dispatch.issue.TEST-1.updated", "lost-2")
	publishAll(t, js, "notifications.github.org.repo.pr.1", "lost-3")
	publishAll(t, js, "notifications.github.org.repo.pr.1", "kept-4")
	publishAll(t, js, "notifications.dispatch.issue.TEST-1.updated", "kept-5")
	waitUntil(t, "all five stored and acknowledged", 15*time.Second, func() bool { return len(tables.raws()) == 5 && settled(js) })
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 4}); err != nil {
		t.Fatal(err)
	}
	stop()
	tables.restore(backup)
	startWriter(t, url, replica)
	// The read-back writes its gap after its inserts; only its last checkpoint, written after the
	// gap, covers through 5.
	waitUntil(t, "the read-back's last checkpoint", 15*time.Second, func() bool { return tables.checkpoint().Covered >= 5 })
	if got := tables.raws(); len(got) != 3 || got["kept-1"] != 1 {
		t.Fatalf("stored rows = %v, want kept-1, kept-4 and kept-5 once each", got)
	}
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@readback", First: 2, Last: 3, Reason: reasonExpired}}
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v: only the sequences the stream no longer holds", got, want)
	}
}

// A restore under a running writer raises no error in any of its requests, and the store's newest
// checkpoint is then older than the last one the writer wrote.
func TestStoreRestoredUnderARunningWriterIsReadBack(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "restored-live")
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	publishAll(t, js, "notifications.legion.p.state", "early-1", "early-2")
	stop := startWriter(t, url, replica)
	waitUntil(t, "the early messages stored", 15*time.Second, func() bool { return len(tables.raws()) == 2 && settled(js) })
	stop()
	startWriter(t, url, replica)
	waitUntil(t, "coverage through early-2", 15*time.Second, func() bool { return tables.checkpoint().Covered == 2 })
	backup := tables.copy()
	publishAll(t, js, "notifications.dispatch.issue.TEST-1.updated", "late-3", "late-4")
	waitUntil(t, "the late messages stored and seen", 15*time.Second, func() bool {
		return len(tables.raws()) == 4 && settled(js) && tables.checkpoint().LastSeen == 4
	})
	tables.restore(backup)
	publishAll(t, js, "notifications.github.org.repo.pr.1", "after-restore")
	waitUntil(t, "after-restore stored", 30*time.Second, func() bool { return tables.raws()["after-restore"] == 1 && settled(js) })
	if got, want := tables.raws(), map[string]int{"early-1": 1, "early-2": 1, "late-3": 1, "late-4": 1, "after-restore": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v", got, want)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none: the stream holds every message", gaps)
	}
}

// The running writer has covered b-3 and b-4 when the store is restored to a backup that covers
// only a-2. The writer's own checkpoint is ahead of the store's, and the store's coverage must win:
// the two messages the restore took back are read back.
func TestRestoreBelowTheRunningWritersCoverageIsReadBack(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "below-coverage")
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	ctx := context.Background()
	w := stepWriter(t, js, url, server)
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	storeAndCover := func(payloads ...string) {
		t.Helper()
		publishAll(t, js, "notifications.legion.p.state", payloads...)
		msgs, err := sub.Fetch(len(payloads), nats.MaxWait(5*time.Second))
		if err != nil || len(msgs) != len(payloads) {
			t.Fatalf("fetched %d of %d: %v", len(msgs), len(payloads), err)
		}
		if err := w.insertAndAck(ctx, msgs); err != nil {
			t.Fatal(err)
		}
		if err := w.checkCoverage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	storeAndCover("a-1", "a-2")
	backup := tables.copy()
	storeAndCover("b-3", "b-4")
	if w.covered != 4 {
		t.Fatalf("the writer covers through %d before the restore, want 4: the case judges nothing", w.covered)
	}
	tables.restore(backup)
	if err := w.checkCoverage(ctx); !errors.Is(err, errStoreBehind) {
		t.Fatalf("coverage check after the restore: %v, want the store found behind", err)
	}
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := tables.raws(), map[string]int{"a-1": 1, "a-2": 1, "b-3": 1, "b-4": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v; coverage %d", got, want, tables.checkpoint().Covered)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none: the stream holds every message", gaps)
	}
}

// A restore can leave Keeper the block of the batch that first stored the rows it took back; the
// read-back stores them again all the same.
func TestReadBackAfterARestoreThatKeepsBlockHistoryStoresTheRows(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "block-history")
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	publishAll(t, js, "notifications.legion.p.state", "early-1", "early-2")
	stop := startWriter(t, url, replica)
	waitUntil(t, "the early messages stored", 15*time.Second, func() bool { return len(tables.raws()) == 2 && settled(js) })
	stop()
	stop = startWriter(t, url, replica)
	waitUntil(t, "coverage through early-2", 15*time.Second, func() bool { return tables.checkpoint().Covered == 2 })
	stop()
	backup := tables.copy()
	publishAll(t, js, "notifications.legion.p.state", "late-3", "late-4")
	stop = startWriter(t, url, replica)
	waitUntil(t, "the late messages stored in one batch", 15*time.Second, func() bool { return len(tables.raws()) == 4 && settled(js) })
	stop()
	tables.restoreKeepingBlockHistory(backup)
	startWriter(t, url, replica)
	waitUntil(t, "the read-back's checkpoint", 15*time.Second, func() bool { return tables.checkpoint().Covered == 4 })
	if got, want := tables.raws(), map[string]int{"early-1": 1, "early-2": 1, "late-3": 1, "late-4": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v", got, want)
	}
}

// A gap row written after the backup is rolled back while Keeper keeps the insert that wrote it;
// the writer finds the same range gone again and must store the gap again.
func TestGapRolledBackKeepingBlockHistoryIsWrittenAgain(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "gap-rolled-back")
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	publishAll(t, js, "notifications.legion.p.state", "early-1", "early-2")
	stop := startWriter(t, url, server)
	waitUntil(t, "the early messages stored", 15*time.Second, func() bool { return len(tables.raws()) == 2 && settled(js) })
	stop()
	startWriter(t, url, server)
	waitUntil(t, "coverage through early-2", 15*time.Second, func() bool { return tables.checkpoint().Covered == 2 })
	backup := tables.copy()
	replica.set(false, true)
	publishAll(t, js, "notifications.legion.p.state", "late-3", "late-4", "late-5", "late-6", "late-7")
	waitUntil(t, "the late messages seen", 15*time.Second, func() bool { return tables.checkpoint().LastSeen == 7 })
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 6}); err != nil {
		t.Fatal(err)
	}
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@gap-rolled-back", First: 3, Last: 5, Reason: reasonExpired}}
	waitUntil(t, "the gap for the purged messages", 15*time.Second, func() bool { return slices.Equal(tables.gapList(), want) })
	replica.set(false, false)
	waitUntil(t, "the retained messages stored", 30*time.Second, func() bool { return len(tables.raws()) == 4 && settled(js) })
	tables.restoreKeepingBlockHistory(backup)
	publishAll(t, js, "notifications.github.org.repo.pr.1", "after-rollback")
	waitUntil(t, "the rollback read back", 30*time.Second, func() bool {
		raws := tables.raws()
		return raws["late-6"] == 1 && raws["late-7"] == 1 && raws["after-rollback"] == 1 && tables.checkpoint().Covered >= 7
	})
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v: the rollback took the gap row back and the range is still gone", got, want)
	}
}

// A backup taken after the writer's newest checkpoint write and before a batch's insert is restored
// under the running writer. Unless the writer writes a checkpoint after the insert, the restored
// checkpoint is as new as its own, and the batch is lost with no gap.
func TestBackupTakenAfterTheNewestCheckpointWriteIsReadBack(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "window")
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	ctx := context.Background()
	w := stepWriter(t, js, url, server)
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
	publishAll(t, js, "notifications.legion.p.state", "a-1")
	if err := w.insertAndAck(ctx, fetch()); err != nil {
		t.Fatal(err)
	}
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	publishAll(t, js, "notifications.legion.p.state", "b-2")
	// The coverage check sees b-2 pending and writes last_seen 2, so b-2's insert needs no
	// checkpoint before it.
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	backup := tables.copy()
	if err := w.insertAndAck(ctx, fetch()); err != nil {
		t.Fatal(err)
	}
	tables.restore(backup)
	if err := w.checkCoverage(ctx); err != nil && !errors.Is(err, errStoreBehind) {
		t.Fatal(err)
	}
	restarted := stepWriter(t, js, url, server)
	if err := restarted.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := tables.raws(), map[string]int{"a-1": 1, "b-2": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v; gaps %v, coverage %d", got, want, tables.gapList(), tables.checkpoint().Covered)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none: the stream holds b-2", gaps)
	}
}

// A batch is inserted and never acknowledged, then the store is rolled back while Keeper keeps its
// block history; the durable delivers the same batch again.
func TestRedeliveredBatchAfterARestoreThatKeepsBlockHistoryIsStored(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "redelivery")
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	ctx := context.Background()
	w := stepWriter(t, js, url, server)
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(wait time.Duration) []*nats.Msg {
		t.Helper()
		msgs, err := sub.Fetch(1, nats.MaxWait(wait))
		if err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	publishAll(t, js, "notifications.legion.p.state", "a-1")
	if err := w.insertAndAck(ctx, fetch(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	backup := tables.copy()
	publishAll(t, js, "notifications.legion.p.state", "x-2")
	msgs := fetch(5 * time.Second)
	meta, err := msgs[0].Metadata()
	if err != nil {
		t.Fatal(err)
	}
	// The writer dies after the insert returns and before it acknowledges.
	if err := w.storeCheckpoint(ctx, w.covered, meta.Sequence.Stream, meta.Timestamp); err != nil {
		t.Fatal(err)
	}
	if err := w.insertRows(ctx, []busRow{{seq: meta.Sequence.Stream, subject: msgs[0].Subject, at: meta.Timestamp, raw: msgs[0].Data}}); err != nil {
		t.Fatal(err)
	}
	tables.restoreKeepingBlockHistory(backup)
	restarted := stepWriter(t, js, url, server)
	if err := restarted.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.insertAndAck(ctx, fetch(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := restarted.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if got := tables.raws()["x-2"]; got != 1 {
		t.Fatalf("x-2 stored %d times after its redelivery; gaps %v, coverage %d", got, tables.gapList(), tables.checkpoint().Covered)
	}
}

// A store restored in the middle of a long read-back, from a backup taken before its first insert,
// loses that insert's rows. Only a checkpoint written after each insert shows the restore, as it
// does after each delivered batch.
func TestStoreRestoredDuringAReadBackIsReadBackAgain(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "mid-read-back")
	const count = fetchBatch + 44
	for i := range count {
		publishAll(t, js, "notifications.legion.p.state", fmt.Sprintf("read-back-%d", i+1))
	}
	// The durable acknowledges every message before the writer first starts, so its setup reads all
	// of them back, in two inserts.
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters, AckWait: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	for acknowledged := 0; acknowledged < count; {
		msgs, err := sub.Fetch(count-acknowledged, nats.MaxWait(5*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range msgs {
			if err := msg.AckSync(); err != nil {
				t.Fatal(err)
			}
		}
		acknowledged += len(msgs)
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	var backup *fakeTables
	replica.onBusInsert(func(n int) {
		switch n {
		case 1:
			backup = tables.copy()
		case 2:
			tables.restore(backup)
		}
	})
	startWriter(t, url, server)
	waitUntil(t, "coverage through every message", 30*time.Second, func() bool { return tables.checkpoint().Covered >= count })
	if got := len(tables.raws()); got != count {
		t.Fatalf("stored %d of %d messages; gaps %v", got, count, tables.gapList())
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none: the stream holds every message", gaps)
	}
}

// A durable with no checkpoint acknowledged messages the store holds no record of.
func TestDurableWithoutCheckpointIsReadBack(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "orphan")
	publishAll(t, js, "notifications.legion.p.state", "one-1", "two-2", "three-3")
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: []string{"notifications.legion.>", "notifications.dispatch.>", "notifications.github.>"}, AckWait: 10 * time.Second}); err != nil {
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
	for _, msg := range msgs {
		if err := msg.AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 2}); err != nil {
		t.Fatal(err)
	}
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	startWriter(t, url, replica)
	waitUntil(t, "two-2 and three-3 stored", 15*time.Second, func() bool {
		raws := tables.raws()
		return raws["two-2"] == 1 && raws["three-3"] == 1
	})
	if got := tables.raws(); len(got) != 2 {
		t.Fatalf("stored rows = %v, want two-2 and three-3", got)
	}
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@orphan", First: 1, Last: 1, Reason: reasonExpired}}
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
}
