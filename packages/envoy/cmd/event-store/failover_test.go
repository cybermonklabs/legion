//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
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

// The writer sees unstored-2 and fails over to the second replica, which lags at the checkpoint
// before it. The first replica refuses the insert after taking the checkpoint 1/2; or it does that
// and then goes down, so only the writer's own checkpoint carries last_seen 2; or it is down when
// unstored-2 arrives, so the checkpoint write of last_seen 2 is the request that fails and nothing
// but the writer's memory holds it. The stream is then recreated, or restored below unstored-2.
// The second replica's older row must not hide what the writer saw: unstored-2 leaves a gap row.
func TestFailoverToALaggingReplicaKeepsTheResetGap(t *testing.T) {
	for _, failure := range []string{"insert refused", "down after the checkpoint", "down before the checkpoint"} {
		for _, reason := range []string{reasonRecreated, reasonRestored} {
			t.Run(failure+"/"+reason, func(t *testing.T) {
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
				publishAll(t, js, "notifications.legion.p.state", "stored-1")
				if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
					t.Fatal(err)
				}
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
				lagging.restore(written)
				first.set(failure == "down before the checkpoint", true)
				publishAll(t, js, "notifications.legion.p.state", "unstored-2")
				if err := w.insertAndAck(ctx, fetchOne(t, js)); err == nil {
					t.Fatal("the first replica took the insert")
				}
				wantWritten := uint64(2)
				if failure == "down before the checkpoint" {
					wantWritten = 1
				}
				if failure != "insert refused" {
					first.set(true, false)
				}
				if got, behind := written.checkpoint(), lagging.checkpoint(); got.Covered != 1 || got.LastSeen != wantWritten || behind.LastSeen != 1 || w.clickhouse.current != 1 {
					t.Fatalf("checkpoints %+v written and %+v lagging, writer on replica %d; want 1/%d, a lagging 1/1 and replica 1: the case judges nothing", got, behind, w.clickhouse.current, wantWritten)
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
					t.Fatalf("gaps on the replica the writer failed over to = %v, want %v: unstored-2 lost with no gap; writer last_seen %d", got, want, w.lastSeen)
				}
			})
		}
	}
}

// The first replica answers reads but refuses checkpoint inserts, as a replicated table does once
// its replica loses Keeper and turns read-only. The coverage check, or setup, reads the stream's
// last sequence, 2, and its checkpoint write of last_seen 2 fails, so the writer fails over to the
// second replica, at 1/1. unread-2 was never delivered. The stream is then recreated: the writer
// saw sequence 2, and it must leave a gap row.
func TestFailoverAtAWriteOfTheStreamsLastSequenceKeepsTheResetGap(t *testing.T) {
	for _, step := range []string{"coverage check", "setup"} {
		t.Run(step, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "check")
			written, second := newFakeTables(), newFakeTables()
			first := &fakeReplica{t: t, tables: written}
			var refuse atomic.Bool
			firstServer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if refuse.Load() && r.URL.Query().Get("query") == "INSERT INTO events.writer_checkpoint FORMAT JSONEachRow" {
					http.Error(rw, "table is in readonly mode", http.StatusServiceUnavailable)
					return
				}
				first.ServeHTTP(rw, r)
			}))
			t.Cleanup(firstServer.Close)
			_, secondServer := serveReplica(t, second)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL, secondServer.URL}, client: firstServer.Client()}}
			ctx := context.Background()
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			publishAll(t, js, "notifications.legion.p.state", "stored-1")
			if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
				t.Fatal(err)
			}
			if err := w.checkCoverage(ctx); err != nil {
				t.Fatal(err)
			}
			second.restore(written)
			refuse.Store(true)
			publishAll(t, js, "notifications.legion.p.state", "unread-2")
			write := w.checkCoverage
			if step == "setup" {
				write = w.setup
			}
			if err := write(ctx); err == nil {
				t.Fatalf("the %s wrote to the replica that refuses checkpoint inserts", step)
			}
			first.set(true, false)
			if got, behind := written.checkpoint(), second.checkpoint(); got.LastSeen != 1 || behind.LastSeen != 1 || w.clickhouse.current != 1 {
				t.Fatalf("checkpoints %+v and %+v, writer on replica %d; want last_seen 1 on both and replica 1: the case judges nothing", got, behind, w.clickhouse.current)
			}
			if err := js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "check-replacement")
			publishAll(t, js, "notifications.legion.p.state", "after-reset-1")
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			want := []fakeGap{{Stream: checkpointKey("check"), First: 2, Last: 2, Reason: reasonRecreated}}
			if got := second.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the second replica = %v, want %v: unread-2, seen by the %s, lost with no gap; writer last_seen %d", got, want, step, w.lastSeen)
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

// The second replica stops replicating at 5/5. The stream is then restored, keeping its id, to a
// snapshot whose last sequence is 2, and new-3..new-6 reuse sequences 3..6, which the writer
// stores and covers on the first replica (6/6). The writer fails over to the second replica, or a
// new writer starts there with the first listed second. That replica's row names the same stream,
// and its coverage 5 counts the stream as it was before the restore: it must not keep new-3..new-5
// from being read back.
func TestReplicaLaggingAcrossAStreamRestoreLendsNoCoverage(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%t", restarted), func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "across")
			written, lagging := newFakeTables(), newFakeTables()
			first, firstServer := serveReplica(t, written)
			_, secondServer := serveReplica(t, lagging)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL, secondServer.URL}, client: firstServer.Client()}}
			ctx := context.Background()
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			// store publishes payloads, stores every message the durable has pending, and covers
			// them. After the restore the durable is new and delivers old-1 and old-2 again first.
			store := func(payloads ...string) {
				t.Helper()
				publishAll(t, js, "notifications.legion.p.state", payloads...)
				for {
					info, err := js.ConsumerInfo(streamName, "event-store")
					if err != nil {
						t.Fatal(err)
					}
					if info.NumPending == 0 {
						break
					}
					if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			store("old-1", "old-2")
			snapshot := snapshotStream(t, nc)
			store("old-3", "old-4", "old-5")
			lagging.restore(written)
			restoreStream(t, nc, js, snapshot)
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			store("new-3", "new-4", "new-5", "new-6")
			if got, behind := written.checkpoint(), lagging.checkpoint(); got.Covered != 6 || got.LastSeen != 6 || behind.Covered != 5 || behind.LastSeen != 5 {
				t.Fatalf("checkpoints %+v and lagging %+v, want 6/6 and 5/5: the case judges nothing", got, behind)
			}
			if restarted {
				w = writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{secondServer.URL, firstServer.URL}, client: secondServer.Client()}}
			} else {
				first.set(true, false)
				if err := w.checkCoverage(ctx); err == nil {
					t.Fatal("the coverage check reached the replica that is down")
				}
			}
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			raws := lagging.raws()
			for _, payload := range []string{"new-3", "new-4", "new-5", "new-6"} {
				if raws[payload] != 1 {
					t.Fatalf("the second replica holds %v: %s missing, covered by the pre-restore coverage of its own row; gaps %v, checkpoint %+v", raws, payload, lagging.gapList(), lagging.checkpoint())
				}
			}
			want := []fakeGap{{Stream: checkpointKey("across"), First: 6, Last: 6, Reason: reasonRestored}}
			if got := lagging.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the second replica = %v, want %v", got, want)
			}
		})
	}
}

// The second replica stops replicating at 3/5: the writer covered old-3, then saw old-4 and old-5
// before its next coverage check. The stream is restored, keeping its id, to a snapshot at 2, and
// the writer stores new-3..new-5 at sequences 3..5 and covers 5/5 on the first replica. The writer
// fails over to the second replica, or a new writer starts there with the first listed second. That
// replica's row names last_seen 5 too, the highest, but with old-5's timestamp: its coverage 3
// counts the stream before the restore, and must not keep new-3 from being read back.
func TestReplicaLaggingAcrossAStreamRestoreAtATiedLastSeenLendsNoCoverage(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%t", restarted), func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "tied")
			written, lagging := newFakeTables(), newFakeTables()
			first, firstServer := serveReplica(t, written)
			_, secondServer := serveReplica(t, lagging)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL, secondServer.URL}, client: firstServer.Client()}}
			ctx := context.Background()
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			// deliver publishes payloads and stores every message the durable has pending. After the
			// restore the durable is new and delivers old-1 and old-2 again first.
			deliver := func(payloads ...string) {
				t.Helper()
				publishAll(t, js, "notifications.legion.p.state", payloads...)
				for {
					info, err := js.ConsumerInfo(streamName, "event-store")
					if err != nil {
						t.Fatal(err)
					}
					if info.NumPending == 0 {
						return
					}
					if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
						t.Fatal(err)
					}
				}
			}
			cover := func() {
				t.Helper()
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			deliver("old-1", "old-2")
			cover()
			snapshot := snapshotStream(t, nc)
			deliver("old-3")
			cover()
			deliver("old-4", "old-5")
			lagging.restore(written)
			restoreStream(t, nc, js, snapshot)
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			deliver("new-3", "new-4", "new-5")
			cover()
			if got, behind := written.checkpoint(), lagging.checkpoint(); got.Covered != 5 || got.LastSeen != 5 || behind.Covered != 3 || behind.LastSeen != 5 || got.LastSeenAt == behind.LastSeenAt {
				t.Fatalf("checkpoints %+v and lagging %+v, want 5/5 and 3/5 with different timestamps at 5: the case judges nothing", got, behind)
			}
			if restarted {
				w = writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{secondServer.URL, firstServer.URL}, client: secondServer.Client()}}
			} else {
				first.set(true, false)
				if err := w.checkCoverage(ctx); err == nil {
					t.Fatal("the coverage check reached the replica that is down")
				}
			}
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			raws := lagging.raws()
			for _, payload := range []string{"new-3", "new-4", "new-5"} {
				if raws[payload] != 1 {
					t.Fatalf("the second replica holds %v: %s missing, covered by the pre-restore coverage of its own row; gaps %v, checkpoint %+v", raws, payload, lagging.gapList(), lagging.checkpoint())
				}
			}
			want := []fakeGap{{Stream: checkpointKey("tied"), First: 4, Last: 5, Reason: reasonRestored}}
			if got := lagging.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the second replica = %v, want %v", got, want)
			}
		})
	}
}

// The first replica goes down, so the write of last_seen 2 before unstored-2's insert fails, and the
// writer keeps 2 and fails over to the second replica, at 1/1. Setup there succeeds. Then the
// process restarts before the redelivered unstored-2 is stored, or keeps running (the control), and
// the stream is recreated. The kept 2 must have reached the second replica: unstored-2 leaves a gap
// row either way.
func TestKeptLastSeenSurvivesARestart(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%t", restarted), func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "kept")
			written, second := newFakeTables(), newFakeTables()
			first, firstServer := serveReplica(t, written)
			_, secondServer := serveReplica(t, second)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL, secondServer.URL}, client: firstServer.Client()}}
			ctx := context.Background()
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			publishAll(t, js, "notifications.legion.p.state", "stored-1")
			if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
				t.Fatal(err)
			}
			if err := w.checkCoverage(ctx); err != nil {
				t.Fatal(err)
			}
			second.restore(written)
			first.set(true, false)
			publishAll(t, js, "notifications.legion.p.state", "unstored-2")
			if err := w.insertAndAck(ctx, fetchOne(t, js)); err == nil {
				t.Fatal("the insert reached the replica that is down")
			}
			if got := second.checkpoint(); w.clickhouse.current != 1 || w.lastSeen != 2 || got.Covered != 1 || got.LastSeen != 1 {
				t.Fatalf("writer on replica %d with last_seen %d, second replica at %+v; want replica 1, 2 and 1/1: the case judges nothing", w.clickhouse.current, w.lastSeen, got)
			}
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			afterFailover := second.checkpoint()
			if restarted {
				w = writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{secondServer.URL, firstServer.URL}, client: secondServer.Client()}}
			}
			if err := js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "kept-replacement")
			publishAll(t, js, "notifications.legion.p.state", "after-recreation-1")
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			want := []fakeGap{{Stream: checkpointKey("kept"), First: 2, Last: 2, Reason: reasonRecreated}}
			if got := second.gapList(); !slices.Equal(got, want) {
				t.Fatalf("gaps on the second replica = %v, want %v: unstored-2 lost with no gap; its checkpoint after the failover setup was %+v", got, want, afterFailover)
			}
		})
	}
}

// Two replicas' rows name last_seen 2, with the stream timestamps of two different messages: the
// newer row saw the message the stream holds now, the older one a message a restore has since
// replaced. A starting writer takes the newer row's timestamp, so it reports no restore that it
// handled before, and keeps its coverage.
func TestTiedLastSeenTakesTheNewerRow(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "tie")
	publishAll(t, js, "notifications.legion.p.state", "one-1", "two-2")
	stored := storedReader(t, url)
	msg, err := stored(context.Background(), ">", 2)
	if err != nil {
		t.Fatal(err)
	}
	newer, older := newFakeTables(), newFakeTables()
	now := time.Now().UTC()
	newer.checkpoints = []fakeCheckpoint{{Stream: checkpointKey("tie"), Covered: 2, LastSeen: 2, LastSeenAt: msg.Time.UTC().Format(publishedLayout), At: now.Format(millisLayout)}}
	older.checkpoints = []fakeCheckpoint{{Stream: checkpointKey("tie"), Covered: 2, LastSeen: 2, LastSeenAt: msg.Time.Add(-time.Second).UTC().Format(publishedLayout), At: now.Add(-time.Minute).Format(millisLayout)}}
	_, newerServer := serveReplica(t, newer)
	_, olderServer := serveReplica(t, older)
	w := writer{js: js, stored: stored, clickhouse: clickhouse{urls: []string{newerServer.URL, olderServer.URL}, client: newerServer.Client()}}
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.covered != 2 || len(newer.gapList()) != 0 {
		t.Fatalf("covered %d, gaps %v after setup, want 2 and none: the older row's timestamp reported a restore", w.covered, newer.gapList())
	}
}

// Both replicas hold old-1..old-5 and the checkpoint 5/5 when the second stops replicating. The
// stream is restored, keeping its id, to a snapshot at 2, and new-3..new-5 reuse sequences 3..5 on
// the first replica only. Then the writer moves to the second replica holding a coverage at or below
// that replica's own 5, so setup keeps the writer's coverage rather than the stored row's:
//   - equal/failover: new-3..new-5 are covered on the first (5/5) and the first goes down;
//   - lower/failover: new-3 and new-4 are covered (4/4), the first goes down, and the write before
//     new-5's insert fails, so the writer holds coverage 4 and last_seen 5;
//   - equal/coldstart: a new writer, holding nothing, starts on the second with the first behind it.
//
// The second replica's row saw old-5 at sequence 5: whatever coverage setup kept, that replica lacks
// the messages at the reused sequences, and they must be read back into it.
func TestReplicaLaggingAcrossAStreamRestoreUnderAHeldCoverageLendsNoCoverage(t *testing.T) {
	for _, v := range []struct{ coverage, mode string }{{"equal", "failover"}, {"lower", "failover"}, {"equal", "coldstart"}} {
		t.Run(v.coverage+"/"+v.mode, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "held")
			written, lagging := newFakeTables(), newFakeTables()
			first, firstServer := serveReplica(t, written)
			_, secondServer := serveReplica(t, lagging)
			w := writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{firstServer.URL, secondServer.URL}, client: firstServer.Client()}}
			ctx := context.Background()
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			// deliver publishes payloads and stores every message the durable has pending. After the
			// restore the durable is new and delivers old-1 and old-2 again first.
			deliver := func(payloads ...string) {
				t.Helper()
				publishAll(t, js, "notifications.legion.p.state", payloads...)
				for {
					info, err := js.ConsumerInfo(streamName, "event-store")
					if err != nil {
						t.Fatal(err)
					}
					if info.NumPending == 0 {
						return
					}
					if err := w.insertAndAck(ctx, fetchOne(t, js)); err != nil {
						t.Fatal(err)
					}
				}
			}
			cover := func() {
				t.Helper()
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			deliver("old-1", "old-2")
			cover()
			snapshot := snapshotStream(t, nc)
			deliver("old-3", "old-4", "old-5")
			cover()
			lagging.restore(written)
			restoreStream(t, nc, js, snapshot)
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			wantHeld := uint64(5)
			if v.coverage == "lower" {
				deliver("new-3", "new-4")
				cover()
				first.set(true, false)
				publishAll(t, js, "notifications.legion.p.state", "new-5")
				if err := w.insertAndAck(ctx, fetchOne(t, js)); err == nil {
					t.Fatal("the insert reached the replica that is down")
				}
				wantHeld = 4
			} else {
				deliver("new-3", "new-4", "new-5")
				cover()
			}
			if behind := lagging.checkpoint(); behind.Covered != 5 || behind.LastSeen != 5 || w.covered != wantHeld || w.lastSeen != 5 {
				t.Fatalf("the second replica at %+v, the writer at %d/%d; want 5/5 and %d/5: the case judges nothing", behind, w.covered, w.lastSeen, wantHeld)
			}
			switch {
			case v.mode == "coldstart":
				w = writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{secondServer.URL, firstServer.URL}, client: secondServer.Client()}}
			case v.coverage == "equal":
				first.set(true, false)
				if err := w.checkCoverage(ctx); err == nil {
					t.Fatal("the coverage check reached the replica that is down")
				}
			}
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			// Each new message is on the second replica or inside a gap row there. In lower/failover
			// new-5 was never acknowledged, so the read-back stops before it and the durable delivers
			// it again later; the restore's gap names it meanwhile.
			raws, gaps := lagging.raws(), lagging.gapList()
			for seq, payload := range map[uint64]string{3: "new-3", 4: "new-4", 5: "new-5"} {
				inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.First <= seq && seq <= g.Last })
				if raws[payload] != 1 && !inGap {
					t.Fatalf("the second replica holds %v: %s missing behind the coverage setup kept, in no gap; gaps %v, checkpoint %+v", raws, payload, gaps, lagging.checkpoint())
				}
			}
		})
	}
}

// The same two rows, with the writer starting on the replica that holds the older one: its
// last_seen ties the other's at 2, but its timestamp is of a message a restore has since replaced,
// so its coverage predates the restore, and this replica lacks two-2, which the durable has already
// acknowledged. Setup must find the restore at that row's own last_seen and read two-2 back.
func TestTiedLastSeenOnTheReplicaTheWriterWritesIsChecked(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "tie-swapped")
	publishAll(t, js, "notifications.legion.p.state", "one-1", "two-2")
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters, AckWait: 10 * time.Second}); err != nil {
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
	for _, m := range msgs {
		if err := m.AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	stored := storedReader(t, url)
	msg, err := stored(context.Background(), ">", 2)
	if err != nil {
		t.Fatal(err)
	}
	newer, older := newFakeTables(), newFakeTables()
	now := time.Now().UTC()
	newer.checkpoints = []fakeCheckpoint{{Stream: checkpointKey("tie-swapped"), Covered: 2, LastSeen: 2, LastSeenAt: msg.Time.UTC().Format(publishedLayout), At: now.Format(millisLayout)}}
	older.checkpoints = []fakeCheckpoint{{Stream: checkpointKey("tie-swapped"), Covered: 2, LastSeen: 2, LastSeenAt: msg.Time.Add(-time.Second).UTC().Format(publishedLayout), At: now.Add(-time.Minute).Format(millisLayout)}}
	_, newerServer := serveReplica(t, newer)
	_, olderServer := serveReplica(t, older)
	w := writer{js: js, stored: stored, clickhouse: clickhouse{urls: []string{olderServer.URL, newerServer.URL}, client: olderServer.Client()}}
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := older.raws(), map[string]int{"one-1": 1, "two-2": 1}; !maps.Equal(got, want) {
		t.Fatalf("the replica the writer writes holds %v, want %v: two-2 not read back; gaps %v, checkpoint %+v", got, want, older.gapList(), older.checkpoint())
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
