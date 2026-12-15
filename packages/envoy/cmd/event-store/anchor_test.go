//go:build unix

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// storeDelivered fetches n messages through the writer's durable, in batches as the serve loop
// does, and stores and acknowledges each batch through w.
func storeDelivered(t *testing.T, w *writer, n int) {
	t.Helper()
	sub, err := w.js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	for got := 0; got < n; {
		batch, err := sub.Fetch(n-got, nats.MaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("fetched %d of %d messages: %v", got, n, err)
		}
		if err := w.insertAndAck(context.Background(), batch); err != nil {
			t.Fatal(err)
		}
		got += len(batch)
	}
}

// unaccounted lists each payload, carried by the stream at sequence first onwards, that replica
// neither holds nor covers with a gap row of stream.
func unaccounted(replica *fakeReplica, stream string, first uint64, payloads []string) []string {
	raws, gaps := replica.raws(), replica.gapList()
	var missing []string
	for i, payload := range payloads {
		seq := first + uint64(i)
		inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.Stream == stream && g.First <= seq && seq <= g.Last })
		if raws[payload] != 1 && !inGap {
			missing = append(missing, payload)
		}
	}
	return missing
}

// rowOf is the row of (stream, replica) among rows, or none.
func rowOf(rows []fakeCoverage, stream, replica string) fakeCoverage {
	for _, row := range rows {
		if row.Stream == stream && row.Replica == replica {
			return row
		}
	}
	return fakeCoverage{}
}

// Test 5. The first replica serves and the second is current until it freezes at 5/5 (old-5).
// "restored": the stream is then restored, keeping its id, to a snapshot at 2; new-3..new-8 reuse
// sequences 3..8, and the first replica stores and covers them (8/8). A purge then moves the stream's
// head past 5, as the 72-hour expiry does behind a replica frozen that long. "control": no restore;
// more-6..more-8 are stored and covered on the first replica, and the purge moves the head past 6.
// The first replica then fails and the writer moves to the second. Each message the second replica
// never received must be stored there or lie inside a gap row there.
func TestFrozenReplicaWhoseLastSeenLeftTheStreamVouchesForNothing(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			id := "frozen-" + form
			notificationStream(t, js, id)
			cluster := newFakeCluster(t)
			first, second := cluster.replica("first"), cluster.replica("second")
			ctx := context.Background()
			w := stepWriter(t, js, url, first, second)
			if err := setUp(ctx, &w); err != nil {
				t.Fatal(err)
			}
			cover := func() {
				t.Helper()
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			publishAll(t, js, "notifications.legion.p.state", "old-1", "old-2")
			storeDelivered(t, &w, 2)
			cover()
			var snapshot testnats.StreamSnapshot
			if form == "restored" {
				snapshot = snapshotStream(t, nc)
			}
			publishAll(t, js, "notifications.legion.p.state", "old-3", "old-4", "old-5")
			storeDelivered(t, &w, 3)
			cover()
			frozen := second.own()
			if frozen.Covered != 5 || frozen.LastSeen != 5 {
				t.Fatalf("the second replica's own row %+v, want 5/5 before it freezes: the case judges nothing", frozen)
			}
			second.stop()
			fresh, firstFresh, kept := []string{"more-6", "more-7", "more-8"}, uint64(6), uint64(7)
			delivered := len(fresh)
			if form == "restored" {
				restoreStream(t, nc, js, snapshot)
				if err := setUp(ctx, &w); err != nil {
					t.Fatal(err)
				}
				// The restored stream's new durable delivers old-1 and old-2 again first.
				fresh, firstFresh, kept = []string{"new-3", "new-4", "new-5", "new-6", "new-7", "new-8"}, 3, 6
				delivered = 2 + len(fresh)
			}
			publishAll(t, js, "notifications.legion.p.state", fresh...)
			storeDelivered(t, &w, delivered)
			cover()
			if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: kept}); err != nil {
				t.Fatal(err)
			}
			info, err := js.StreamInfo(streamName)
			if err != nil {
				t.Fatal(err)
			}
			if own, now, raws := first.own(), second.own(), second.raws(); own.Covered != 8 || own.LastSeen != 8 || now != frozen || info.State.FirstSeq != kept || info.State.LastSeq != 8 || slices.ContainsFunc(fresh, func(p string) bool { return raws[p] > 0 }) {
				t.Fatalf("the first replica's own row %+v, the second's %+v (frozen %+v) over %v, the stream %d..%d; want 8/8, the frozen row, none of %v, and the stream %d..8 past the frozen last_seen 5: the case judges nothing", own, now, frozen, raws, info.State.FirstSeq, info.State.LastSeq, fresh, kept)
			}
			first.set(true, false)
			if err := w.checkCoverage(ctx); err == nil {
				t.Fatal("the coverage check reached the replica that is down")
			}
			if err := setUp(ctx, &w); err != nil {
				t.Fatal(err)
			}
			if missing := unaccounted(second, checkpointKey(id), firstFresh, fresh); len(missing) > 0 {
				t.Fatalf("the second replica holds neither %v nor a gap over them: its own row's last_seen 5 left the stream, so nothing showed whether a restore reused the sequences it covered; it holds %v, gaps %v, rows %+v, writer coverage %d", missing, second.raws(), second.gapList(), second.allCoverage(), w.covered)
			}
		})
	}
}

// Test 14, the review's 70/100 case: P misses a same-id restore that S recorded. A writer serving
// S alone stores and covers old-1..old-100, and P fetches them. With S's writer_coverage fetches
// stopped, P alone gets the row (stream, p) covering 100 at old-100, as a writer that served P left
// it, and P's bus fetches stop. P is then down while a new writer, listing S and P, starts on S: no
// row it reads names P and P's address never answers, so its reset after the stream's restore to a
// snapshot at 50 lowers no row of P. It stores new-51..new-70 on S and covers them. P comes back,
// gets S's rows and not its bus rows, and S stops, so the writer moves to P. P's own row names
// last_seen 100 behind S's newer row: P must hold new-51..new-70.
func TestLastSeenOfARowBehindTheNewestFindsTheRestore(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "seventy")
	key := checkpointKey("seventy")
	payloads := func(prefix string, from, through int) []string {
		var named []string
		for i := from; i <= through; i++ {
			named = append(named, fmt.Sprintf("%s-%d", prefix, i))
		}
		return named
	}
	publishAll(t, js, "notifications.legion.p.state", payloads("old", 1, 50)...)
	snapshot := snapshotStream(t, nc)
	publishAll(t, js, "notifications.legion.p.state", payloads("old", 51, 100)...)
	cluster := newFakeCluster(t)
	s, p := cluster.replica("s"), cluster.replica("p")
	ctx := context.Background()
	previous := stepWriter(t, js, url, s)
	if err := setUp(ctx, &previous); err != nil {
		t.Fatal(err)
	}
	storeDelivered(t, &previous, 100)
	if err := previous.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	p.stop(busTable)
	s.stop(coverageTable)
	held := rowOf(p.allCoverage(), key, "s")
	if held.Covered != 100 || held.LastSeen != 100 {
		t.Fatalf("P holds S's row %+v, want 100/100: the case judges nothing", held)
	}
	seeded := held
	seeded.Replica = "p"
	seedCoverage(t, p, seeded)
	p.set(true, false)

	w := stepWriter(t, js, url, s, p)
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	restoreStream(t, nc, js, snapshot)
	publishAll(t, js, "notifications.legion.p.state", payloads("new", 51, 70)...)
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	// The restored stream's new durable delivers old-1..old-50 again before new-51..new-70.
	storeDelivered(t, &w, 70)
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	p.set(false, false)
	rows, raws := p.allCoverage(), p.raws()
	ownRow, sRow := rowOf(rows, key, "p"), rowOf(rows, key, "s")
	info, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	_, keyed := w.keys["p"]
	if ownRow != seeded || sRow.Covered != 70 || sRow.LastSeen != 70 || sRow.At <= ownRow.At {
		t.Fatalf("P holds (stream, p) %+v and (stream, s) %+v; want the seeded %+v behind S's newer row covering 70/70: the case judges nothing", ownRow, sRow, seeded)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(raws)), slices.Sorted(slices.Values(payloads("old", 1, 100)))) {
		t.Fatalf("P holds %v, want old-1..old-100 and none of new-51..new-70: the case judges nothing", raws)
	}
	if w.known["p"] || keyed || w.clickhouse.identity(1).macro != "" {
		t.Fatalf("the writer learned P before the move (known %v, keys %v, identity %+v): its reset lowered P's row, the case judges nothing", w.known, w.keys, w.clickhouse.identity(1))
	}
	if info.State.LastSeq != 70 {
		t.Fatalf("the stream's last sequence is %d, want 70, below P's last_seen 100: the case judges nothing", info.State.LastSeq)
	}
	s.set(true, false)
	if err := w.checkCoverage(ctx); err == nil {
		t.Fatal("the coverage check reached the replica that is down")
	}
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	if raws := p.raws(); slices.ContainsFunc(payloads("new", 51, 70), func(payload string) bool { return raws[payload] != 1 }) {
		t.Fatalf("P holds %v, want each of new-51..new-70 once: its own row's last_seen 100, behind S's newer row, names a restore the writer did not take; gaps %v, rows %+v, writer coverage %d", raws, p.gapList(), p.allCoverage(), w.covered)
	}
}

// The recreation closure. The writer serves S, and P is current until P's events.gaps fetches stop.
// The writer then sees unstored-3, which it never stores, and writes last_seen 3 to both rows. The
// stream is recreated under a new id, so S records the gap 3..3 of the old stream; P gets S's rows
// and not that gap. S stops, and the writer moves to P ("failover"), or a new writer starts there
// ("coldstart"). P's own row of the old stream covers 2 below that stream's last_seen 3, and P must
// hold the old stream's gap over 3.
func TestRecreationClosureLeavesTheGapOnAReplicaWhoseGapsLag(t *testing.T) {
	for _, mode := range []string{"failover", "coldstart"} {
		t.Run(mode, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "closed")
			oldKey := checkpointKey("closed")
			cluster := newFakeCluster(t)
			s, p := cluster.replica("s"), cluster.replica("p")
			ctx := context.Background()
			w := stepWriter(t, js, url, s, p)
			if err := setUp(ctx, &w); err != nil {
				t.Fatal(err)
			}
			cover := func() {
				t.Helper()
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			publishAll(t, js, "notifications.legion.p.state", "old-1", "old-2")
			storeDelivered(t, &w, 2)
			cover()
			p.stop(gapsTable)
			publishAll(t, js, "notifications.legion.p.state", "unstored-3")
			cover()
			if err := js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "reopened")
			if err := setUp(ctx, &w); err != nil {
				t.Fatal(err)
			}
			publishAll(t, js, "notifications.legion.p.state", "after-1")
			storeDelivered(t, &w, 1)
			want := fakeGap{Stream: oldKey, First: 3, Last: 3, Reason: reasonRecreated}
			pRow, pGaps := rowOf(p.allCoverage(), oldKey, "p"), p.gapList()
			if sGaps := s.gapList(); !slices.Equal(sGaps, []fakeGap{want}) || len(pGaps) != 0 || pRow.Covered != 2 || pRow.LastSeen != 3 || w.stream != checkpointKey("reopened") {
				t.Fatalf("S holds gaps %v, P gaps %v and its row of the old stream %+v, the writer works from %q; want %v on S alone, P's row 2/3 and the new stream: the case judges nothing", sGaps, pGaps, pRow, w.stream, want)
			}
			s.set(true, false)
			switch mode {
			case "failover":
				if err := w.checkCoverage(ctx); err == nil {
					t.Fatal("the coverage check reached the replica that is down")
				}
			case "coldstart":
				w = stepWriter(t, js, url, p, s)
			}
			if err := setUp(ctx, &w); err != nil {
				t.Fatal(err)
			}
			if gaps := p.gapList(); !slices.Contains(gaps, want) {
				t.Fatalf("P holds gaps %v, want %v: the old stream's unstored-3, seen past P's coverage 2, left no record there; rows %+v", gaps, want, p.allCoverage())
			}
		})
	}
}

// A restart right after a closure. The writer serves S with P current, sees unstored-3, and the
// stream is recreated; S records the old stream's gap 3..3. The writer stores and covers live-1..
// live-4 on the new stream, and a purge moves its head to 3. The next setup closes the old stream:
// its row (old, S) rises to 3, the newest row in the table. The process restarts before it writes a
// row of the new stream. The new writer must work from the stream NATS carries now, and write no gap
// row and read nothing back.
func TestRestartAfterAClosureTakesTheStreamNATSCarries(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "dead")
	deadKey, liveKey := checkpointKey("dead"), checkpointKey("live")
	cluster := newFakeCluster(t)
	s, p := cluster.replica("s"), cluster.replica("p")
	ctx := context.Background()
	w := stepWriter(t, js, url, s, p)
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	cover := func() {
		t.Helper()
		if err := w.checkCoverage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	publishAll(t, js, "notifications.legion.p.state", "old-1", "old-2")
	storeDelivered(t, &w, 2)
	cover()
	publishAll(t, js, "notifications.legion.p.state", "unstored-3")
	cover()
	if err := js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "live")
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	publishAll(t, js, "notifications.legion.p.state", "live-1", "live-2", "live-3", "live-4")
	storeDelivered(t, &w, 4)
	cover()
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 3}); err != nil {
		t.Fatal(err)
	}
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	rows, gaps, inserted := s.allCoverage(), s.gapList(), s.insertedRows()
	newest := slices.MaxFunc(rows, func(a, b fakeCoverage) int { return strings.Compare(a.At, b.At) })
	if want := []fakeGap{{Stream: deadKey, First: 3, Last: 3, Reason: reasonRecreated}}; newest.Stream != deadKey || newest.Replica != "s" || newest.Covered != 3 || rowOf(rows, liveKey, "s").Covered != 4 || !slices.Equal(gaps, want) {
		t.Fatalf("S's newest row %+v of %+v, gaps %v; want the closure's row (old stream, s) covering 3, (new stream, s) covering 4 and %v: the case judges nothing", newest, rows, gaps, want)
	}
	restarted := stepWriter(t, js, url, s, p)
	if err := setUp(ctx, &restarted); err != nil {
		t.Fatal(err)
	}
	if restarted.stream != liveKey {
		t.Fatalf("the restarted writer works from %q, want the stream NATS carries, %q", restarted.stream, liveKey)
	}
	if now := s.gapList(); !slices.Equal(now, gaps) {
		t.Fatalf("S holds gaps %v after the restart, want %v unchanged: the restart took the dead stream's row and wrote a false gap", now, gaps)
	}
	if now := s.insertedRows(); now != inserted {
		t.Fatalf("the restart inserted %d bus rows, want none: it read back the new stream from coverage 0", now-inserted)
	}
}

// The review's L1: a row this process only read is not its own. The second replica stops fetching
// events.bus with its own row at 5/5, and then fetches the first replica's row at 6/6. The stream is
// restored, keeping its id, to a snapshot at 2; new-3..new-7 reuse sequences 3..7 and are purged
// past 7 before any writer reads the stream. The first replica then fails. "failover": a writer
// process that started on the first replica after the freeze, and so only read the second's row,
// moves to it. "coldstart": a new writer process starts on the second replica. Its own row's
// last_seen, 5, left the stream, and no row says whether it predates a restore: the second replica
// must hold each of new-3..new-5 or a gap over it.
func TestRowOnlyReadBehindAnUnseenRestoreVouchesForNothing(t *testing.T) {
	for _, mode := range []string{"failover", "coldstart"} {
		t.Run(mode, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			id := "read-row-" + mode
			notificationStream(t, js, id)
			cluster := newFakeCluster(t)
			first, second := cluster.replica("first"), cluster.replica("second")
			ctx := context.Background()
			cover := func(w *writer) {
				t.Helper()
				if err := w.checkCoverage(ctx); err != nil {
					t.Fatal(err)
				}
			}
			w := stepWriter(t, js, url, first, second)
			if err := setUp(ctx, &w); err != nil {
				t.Fatal(err)
			}
			publishAll(t, js, "notifications.legion.p.state", "old-1", "old-2")
			storeDelivered(t, &w, 2)
			cover(&w)
			snapshot := snapshotStream(t, nc)
			publishAll(t, js, "notifications.legion.p.state", "old-3", "old-4", "old-5")
			storeDelivered(t, &w, 3)
			cover(&w)
			second.stop(busTable)
			publishAll(t, js, "notifications.legion.p.state", "old-6")
			storeDelivered(t, &w, 1)
			cover(&w)
			frozen := second.own()
			if peer := second.coverage("first"); frozen.Covered != 5 || frozen.LastSeen != 5 || peer.Covered != 6 || peer.LastSeen != 6 {
				t.Fatalf("the second replica's own row %+v and its copy of the first's %+v, want 5/5 and 6/6: the case judges nothing", frozen, peer)
			}
			var next writer
			if mode == "failover" {
				next = stepWriter(t, js, url, first, second)
				if err := setUp(ctx, &next); err != nil {
					t.Fatal(err)
				}
				if read := next.keys["second"]; read.Covered != 5 || len(next.written) != 0 {
					t.Fatalf("the new writer holds the second's row %+v and wrote %+v; want the frozen row, read, and nothing written: the case judges nothing", read, next.written)
				}
			}
			restoreStream(t, nc, js, snapshot)
			fresh := []string{"new-3", "new-4", "new-5", "new-6", "new-7"}
			publishAll(t, js, "notifications.legion.p.state", fresh...)
			if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 8}); err != nil {
				t.Fatal(err)
			}
			first.set(true, false)
			if mode == "failover" {
				if err := next.checkCoverage(ctx); err == nil {
					t.Fatal("the coverage check reached the replica that is down")
				}
			} else {
				next = stepWriter(t, js, url, second, first)
			}
			if err := setUp(ctx, &next); err != nil {
				t.Fatal(err)
			}
			cover(&next)
			if missing := unaccounted(second, checkpointKey(id), 3, fresh[:3]); len(missing) > 0 {
				t.Fatalf("the second replica holds neither %v nor a gap over them: the writer took a row it never wrote as its own; it holds %v, gaps %v, rows %+v, writer coverage %d", missing, second.raws(), second.gapList(), second.allCoverage(), next.covered)
			}
		})
	}
}

// The review's L2: a reset whose writes fail stays pending. The writer stores and covers old-1..old-5
// on both replicas. The stream is restored, keeping its id, to a snapshot at 2, and new-3..new-7
// reuse sequences 3..7. The first replica refuses coverage inserts, so setup finds the restore and
// its reset's insert fails, moving the writer to the second replica. A purge then moves the
// stream's head past 7 before the next setup reads the stream, so nothing there finds the restore
// again: the second replica must hold each of new-3..new-5 or a gap over it.
func TestRefusedResetIsWrittenAtTheNextSetup(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	id := "refused-reset"
	notificationStream(t, js, id)
	cluster := newFakeCluster(t)
	first, second := cluster.replica("first"), cluster.replica("second")
	ctx := context.Background()
	w := stepWriter(t, js, url, first, second)
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	cover := func() {
		t.Helper()
		if err := w.checkCoverage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	publishAll(t, js, "notifications.legion.p.state", "old-1", "old-2")
	storeDelivered(t, &w, 2)
	cover()
	snapshot := snapshotStream(t, nc)
	publishAll(t, js, "notifications.legion.p.state", "old-3", "old-4", "old-5")
	storeDelivered(t, &w, 3)
	cover()
	restoreStream(t, nc, js, snapshot)
	fresh := []string{"new-3", "new-4", "new-5", "new-6", "new-7"}
	publishAll(t, js, "notifications.legion.p.state", fresh...)
	first.refuseCoverageInserts(true)
	refused := setUp(ctx, &w)
	if own, peer := first.own(), second.own(); refused == nil || w.clickhouse.serving() != "second" || own.Covered != 5 || peer.Covered != 5 {
		t.Fatalf("setup with the reset's insert refused returned %v and serves %q; the replicas' own rows %+v and %+v; want an error, the second replica, and both rows still covering 5: the case judges nothing", refused, w.clickhouse.serving(), own, peer)
	}
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 8}); err != nil {
		t.Fatal(err)
	}
	if err := setUp(ctx, &w); err != nil {
		t.Fatal(err)
	}
	storeThroughLast(t, &w)
	cover()
	if missing := unaccounted(second, checkpointKey(id), 3, fresh[:3]); len(missing) > 0 {
		t.Fatalf("the second replica holds neither %v nor a gap over them: the refused reset was lost; it holds %v, gaps %v, rows %+v, writer coverage %d", missing, second.raws(), second.gapList(), second.allCoverage(), w.covered)
	}
}
