//go:build eventstorelive

package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestLiveStackCases are the cases that need the real stack: a real kill, a real clone, a real
// fetch failpoint, a real server profile, a real query log, a third replica, real Keeper reads of
// replicas down or refused, and real SIGSTOPs.
func TestLiveStackCases(t *testing.T) {
	r := newLiveRig(t)
	r.run("source-replica-killed", r.sourceReplicaKilled)
	r.run("clone-missing-an-earlier-part", r.cloneMissingAnEarlierPart)
	r.run("within-table-order", r.withinTableOrder)
	r.run("synchronous-inserts", r.synchronousInserts)
	r.run("unlisted-replica-counted", r.unlistedReplicaCounted)
	r.run("view-error-the-profile-ignores", r.viewErrorTheProfileIgnores)
	r.run("mark-without-quorum/one-part-blocked", func() { r.markWithoutQuorum(true) })
	r.run("mark-without-quorum/every-part-fetched", func() { r.markWithoutQuorum(false) })
	r.run("replica-down/both-up", func() { r.replicaDown(false) })
	r.run("replica-down/ten-minutes", func() { r.replicaDown(true) })
	r.run("replica-read-refused/grant-in-place", func() { r.replicaReadRefused(false) })
	r.run("replica-read-refused/five-minutes", func() { r.replicaReadRefused(true) })
	r.run("created-of-an-anchor/running", func() { r.createdOfAnAnchor("running") })
	r.run("created-of-an-anchor/stopped", func() { r.createdOfAnAnchor("stopped") })
	r.run("created-of-an-anchor/delete-without-restore", func() { r.createdOfAnAnchor("control") })
	r.run("two-writers-across-a-stream-restore", r.twoWritersAcrossAStreamRestore)
}

// stopMerges stops merges of every events table on every running replica, so no merge entry of a
// replication queue takes a failpoint meant for a fetch.
func (r *liveRig) stopMerges() {
	for _, table := range liveTables {
		r.onRunning("SYSTEM STOP MERGES events." + table)
	}
}

// waitInjected waits until replica i's replication queue holds an events.bus entry the failpoint
// failed, and returns the part it names.
func (r *liveRig) waitInjected(i int) string {
	r.t.Helper()
	var part string
	r.until("a failed fetch of events.bus on the "+liveServices[i]+" replica", time.Minute, func() (bool, string) {
		part = r.must(i, "SELECT new_part_name FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND last_exception LIKE '%Injecting fault%' FORMAT TabSeparated")
		return part != "" && !strings.Contains(part, "\n"), part
	})
	return part
}

// sourceReplicaKilled: the survivor's queue holds the newest parts when the source replica is
// killed for real. The survivor stops fetching events.bus before the newest batch, the source is
// killed, the survivor fetches again, the running writer goes on, then a new writer process; the
// survivor holds every row itself.
func (r *liveRig) sourceReplicaKilled() {
	r.fresh("source-killed")
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.must(1, "SYSTEM STOP FETCHES events.bus")
	r.must(1, "SYSTEM STOP FETCHES events.bus_items")
	newest := r.publish("newest", 1, 3)
	r.waitStored(0, newest, time.Minute)
	r.until("the newest batch held by the survivor or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return len(r.unheld(1, newest)) == 0 || m.through >= newest[2].seq, fmt.Sprintf("mark %+v", m)
	})
	queued := r.must(1, "SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND type = 'GET_PART'")
	if queued == "0" {
		r.t.Fatal("the survivor's queue holds no fetch of events.bus: the case judges nothing")
	}
	r.killReplica(0)
	r.must(1, "SYSTEM START FETCHES events.bus")
	r.must(1, "SYSTEM START FETCHES events.bus_items")
	after := r.publish("after", 1, 3)
	r.waitStored(1, after, 2*time.Minute)
	r.killWriters()
	r.startWriter("cold-start", writerOpts{})
	more := r.publish("more", 1, 3)
	r.waitStored(1, more, 2*time.Minute)
	all := slices.Concat(early, newest, after, more)
	if missing := r.unheld(1, newest); len(missing) > 0 {
		r.t.Errorf("rule 7: the survivor does not hold %s itself", sample(missing))
	}
	if missing := r.lacking(1, all); len(missing) > 0 {
		r.t.Fatalf("the survivor of the killed source lacks %s", sample(missing))
	}
	r.startReplica(0)
	r.note("the source killed with %s fetches of events.bus queued on the survivor: the survivor holds every message itself after the failover and a cold start", queued)
}

// cloneMissingAnEarlierPart: a real clone. The writer lists the second first, so its inserts go
// there; the first's fetch of the earlier batch fails (replicated_queue_fail_next_entry); the newest
// batch replicates; the earlier batch is purged from the stream; the second is marked lost and
// clones the first (its server log records the mimic), detaching any part the first lacks; the
// first stops and the writer moves onto the clone, which must hold the earlier batch or a gap over
// it. The note says whether the first held the earlier batch at the clone (by its fetch's retry or
// by rule 7's insert) and which parts the clone detached.
func (r *liveRig) cloneMissingAnEarlierPart() {
	r.fresh("clone")
	r.startWriter("writer", writerOpts{order: []int{1, 0}})
	before := r.publish("before", 1, 3)
	r.waitStored(0, before, time.Minute)
	r.waitMarkThrough(1, before[2].seq, time.Minute)
	r.stopMerges()
	r.must(0, "SYSTEM STOP FETCHES events.bus_items")
	r.must(0, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
	earlier := r.publish("earlier", 1, 20)
	part := r.waitInjected(0)
	r.must(0, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
	r.waitStored(1, earlier, time.Minute)
	r.until("the earlier batch held by the first or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(1)
		return len(r.unheld(0, earlier)) == 0 || m.through >= earlier[19].seq, fmt.Sprintf("mark %+v", m)
	})
	r.must(0, "SYSTEM START FETCHES events.bus_items")
	newest := r.publish("newest", 1, 3)
	r.waitStored(0, newest, time.Minute)
	r.waitMarkThrough(1, newest[2].seq, time.Minute)
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: newest[0].seq}); err != nil {
		r.t.Fatal(err)
	}
	firstHeld := len(r.unheld(0, earlier)) == 0
	mimics := func() int {
		n, _ := strconv.Atoi(r.shell(1, `grep -c -E 'events\.bus \(.*Will mimic' /var/log/clickhouse-server/clickhouse-server.log; true`))
		return n
	}
	mimicsBefore := mimics()
	r.stopReplica(1)
	isLost := "/event-store/events/bus/replicas/second/is_lost"
	r.keeper("set '" + isLost + "' '1'")
	if lost := r.keeper("get '" + isLost + "'"); lost != "1" {
		r.t.Fatalf("Keeper holds %s = %q after setting it to 1", isLost, lost)
	}
	r.startReplica(1)
	cloned := func() (bool, string) {
		lost := r.keeper("get '" + isLost + "'")
		n := mimics()
		detached := r.must(1, "SELECT groupArray(concat(name, ' (', ifNull(reason, ''), ')')) FROM system.detached_parts WHERE database = 'events' AND table = 'bus'")
		return lost == "0" && n > mimicsBefore && len(r.unheld(1, newest)) == 0, fmt.Sprintf("is_lost %s, %d mimics of events.bus in the second's server log (%d before), events.bus parts detached on the second %s", lost, n, mimicsBefore, detached)
	}
	deadline := time.Now().Add(2 * time.Minute)
	done, state := cloned()
	for ; !done; done, state = cloned() {
		if time.Now().After(deadline) {
			log := r.shell(1, "grep -i -E 'clon|mimic|is_lost|lost replica' /var/log/clickhouse-server/clickhouse-server.log | grep -i 'events.bus' | tail -n 20; true")
			r.t.Fatalf("the second did not clone the first within 2 minutes: %s; its server log:\n%s", state, log)
		}
		time.Sleep(time.Second)
	}
	r.stopReplica(0)
	marker := r.publish("marker", 1, 1)
	r.waitStored(1, marker, 2*time.Minute)
	r.killWriters()
	r.startWriter("cold-start", writerOpts{order: []int{1, 0}})
	more := r.publish("more", 1, 1)
	r.waitStored(1, more, 2*time.Minute)
	if missing := r.lacking(1, slices.Concat(before, earlier, newest, marker, more)); len(missing) > 0 {
		r.t.Fatalf("the clone lacks %s after the move", sample(missing))
	}
	r.startReplica(0)
	r.note("the first's fetch of part %s failed (the first held the earlier batch at the clone: %t); the second, marked lost, cloned the first: %s; after the move it holds the earlier batch or a gap over it", part, firstHeld, state)
}

// withinTableOrder: within events.bus, a later part reaches the second before an earlier one,
// whose fetch the failpoint fails; the earlier batch is purged from the stream; the first stops and
// a new writer process starts on the second, which must hold the earlier batch or a gap. The
// failpoint fails the fetch once, and rule 7 sends the batch whose quorum it held back to the
// second as well, so the note records whether the failed fetch was still queued when the first
// stopped, and whether the second held the earlier batch itself.
func (r *liveRig) withinTableOrder() {
	r.fresh("within-table-order")
	r.startWriter("writer", writerOpts{})
	before := r.publish("before", 1, 2)
	r.waitStored(1, before, time.Minute)
	r.waitMarkThrough(0, before[1].seq, time.Minute)
	r.stopMerges()
	r.must(1, "SYSTEM STOP FETCHES events.bus_items")
	r.must(1, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
	earlier := r.publish("earlier", 1, 3)
	part := r.waitInjected(1)
	r.must(1, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
	r.waitStored(0, earlier, time.Minute)
	r.until("the earlier batch held by the second or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return len(r.unheld(1, earlier)) == 0 || m.through >= earlier[2].seq, fmt.Sprintf("mark %+v", m)
	})
	r.must(1, "SYSTEM START FETCHES events.bus_items")
	later := r.publish("later", 1, 3)
	r.waitStored(1, later, time.Minute)
	r.waitMarkThrough(0, later[2].seq, time.Minute)
	last := r.publish("last", 1, 3)
	r.waitStored(1, last, time.Minute)
	r.waitMarkThrough(0, last[2].seq, time.Minute)
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: later[0].seq}); err != nil {
		r.t.Fatal(err)
	}
	r.killWriters()
	queued := r.must(1, fmt.Sprintf("SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND new_part_name = %s", quote(part)))
	held := len(r.unheld(1, earlier)) == 0
	r.killReplica(0)
	r.startWriter("cold-start", writerOpts{})
	more := r.publish("more", 1, 1)
	r.waitStored(1, more, 2*time.Minute)
	if missing := r.lacking(1, slices.Concat(before, earlier, later, last, more)); len(missing) > 0 {
		r.t.Fatalf("the second lacks %s after the cold start", sample(missing))
	}
	r.startReplica(0)
	r.note("the second's fetch of part %s failed while later parts reached it (still queued when the first was killed: %s; the second held the earlier batch itself: %t); after the cold start it holds the earlier batch or a gap over it", part, queued, held)
}

// synchronousInserts: every insert the writer sends is synchronous in the server's own query log.
func (r *liveRig) synchronousInserts() {
	r.fresh("synchronous-inserts")
	began := time.Now().Add(-2 * time.Second)
	r.startWriter("writer", writerOpts{})
	msgs := r.publish("sync", 1, 300)
	r.waitStored(0, msgs, time.Minute)
	r.waitMarkThrough(0, msgs[299].seq, time.Minute)
	r.onRunning("SYSTEM FLUSH LOGS")
	total, asynchronous := 0, 0
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT count(), countIf(Settings['async_insert'] != '0' OR ProfileEvents['AsyncInsertQuery'] > 0) FROM system.query_log WHERE user = %s AND query_kind = 'Insert' AND type = 'QueryFinish' AND event_time >= toDateTime(%s, 'UTC') FORMAT TabSeparated", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		fields := strings.Split(answer, "\t")
		n, _ := strconv.Atoi(fields[0])
		a, _ := strconv.Atoi(fields[1])
		total, asynchronous = total+n, asynchronous+a
	}
	if total == 0 {
		r.t.Fatal("the query log holds no insert of the writer: the case judges nothing")
	}
	if asynchronous > 0 {
		r.t.Fatalf("%d of the writer's %d inserts ran without async_insert=0 or as asynchronous inserts", asynchronous, total)
	}
	r.note("the query log of both replicas holds %d finished inserts of the writer, each with async_insert '0' and no asynchronous insert", total)
}

// unlistedReplicaCounted: a third replica, active and fetching but not in CLICKHOUSE_URLS, while
// the second listed replica's events.bus fetches stop. insert_quorum counts it, 3, so no mark is
// appended over rows the second lacks; once the first is lost, the second holds every row a mark
// claims.
func (r *liveRig) unlistedReplicaCounted() {
	r.fresh("unlisted-replica")
	r.startReplica(2)
	r.createStore(2)
	began := time.Now().Add(-2 * time.Second)
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitStored(2, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.must(1, "SYSTEM STOP FETCHES events.bus")
	late := r.publish("late", 1, 3)
	r.waitStored(0, late, time.Minute)
	r.waitStored(2, late, time.Minute)
	r.until("the late batch held by the second or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return len(r.unheld(1, late)) == 0 || m.through >= late[2].seq, fmt.Sprintf("mark %+v", m)
	})
	r.onRunning("SYSTEM FLUSH LOGS")
	quorums := map[string]bool{}
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT DISTINCT Settings['insert_quorum'] FROM system.query_log WHERE user = %s AND query_kind = 'Insert' AND type != 'QueryStart' AND startsWith(query, 'INSERT INTO events.bus ') AND Settings['insert_quorum'] != '' AND event_time >= toDateTime(%s, 'UTC') FORMAT TabSeparated", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		for value := range strings.FieldsSeq(answer) {
			quorums[value] = true
		}
	}
	if !quorums["3"] || quorums["2"] {
		r.t.Errorf("the writer's quorum inserts into events.bus carried insert_quorum %v, want 3 alone", slices.Sorted(maps.Keys(quorums)))
	}
	r.stopReplica(0)
	claimed, ok := r.newestMark(1)
	if !ok {
		r.t.Fatal("the second holds no mark")
	}
	var claims []liveMsg
	for _, m := range slices.Concat(early, late) {
		if m.seq <= claimed.through {
			claims = append(claims, m)
		}
	}
	if missing := r.unheld(1, claims); len(missing) > 0 {
		r.t.Errorf("a mark claims through %d, yet the second lacks %s", claimed.through, sample(missing))
	}
	r.must(1, "SYSTEM START FETCHES events.bus")
	r.startReplica(0)
	r.note("with a third replica active outside CLICKHOUSE_URLS the writer's bus inserts carried insert_quorum %v; with the first lost, the second's newest mark claims through %d and the second holds every row it claims", slices.Sorted(maps.Keys(quorums)), claimed.through)
}

// viewErrorTheProfileIgnores: events_writer's profile sets materialized_views_ignore_errors to 1
// and the second's events.bus_items fetches stop. The bus quorum insert still fails, Code 319, rule
// 7 sends the batch to the second, whose view fills its events.bus_items while its fetches stop,
// and events.bus_items is complete on both once they start.
func (r *liveRig) viewErrorTheProfileIgnores() {
	r.fresh("view-errors")
	r.onRunning("CREATE SETTINGS PROFILE event_store_views SETTINGS materialized_views_ignore_errors = 1 TO " + writerUser)
	if got, err := r.writerClickhouse(0).query(context.Background(), "SELECT toUInt8(getSetting('materialized_views_ignore_errors'))", nil); err != nil || strings.TrimSpace(string(got)) != "1" {
		r.t.Fatalf("control: the writer's user reads materialized_views_ignore_errors as %q (%v), want 1 from its profile", got, err)
	}
	began := time.Now().Add(-2 * time.Second)
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.must(1, "SYSTEM STOP FETCHES events.bus_items")
	batch := r.publish("view", 1, 3)
	r.waitStored(0, batch, time.Minute)
	items := func(i int) int {
		n, _ := strconv.Atoi(r.must(i, fmt.Sprintf("SELECT count() FROM events.bus_items FINAL WHERE stream = %s AND message_key IN (SELECT message_key FROM events.bus FINAL WHERE startsWith(raw, %s))", quote(streamName), quote(`{"id":"view-`))))
		return n
	}
	r.until("the batch's items on the second or the batch marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return items(1) == 3 || m.through >= batch[2].seq, fmt.Sprintf("items on the second %d, mark %+v", items(1), m)
	})
	r.onRunning("SYSTEM FLUSH LOGS")
	codes := map[string]bool{}
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT DISTINCT exception_code FROM system.query_log WHERE user = %s AND query_kind = 'Insert' AND type != 'QueryStart' AND startsWith(query, 'INSERT INTO events.bus ') AND Settings['insert_quorum'] != '' AND event_time >= toDateTime(%s, 'UTC') FORMAT TabSeparated", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		for code := range strings.FieldsSeq(answer) {
			codes[code] = true
		}
	}
	if !codes[strconv.Itoa(codeUnknownQuorumStatus)] {
		r.t.Errorf("the writer's bus quorum inserts answered codes %v, want Code %d for the batch whose view's quorum the second's stopped fetches held back", slices.Sorted(maps.Keys(codes)), codeUnknownQuorumStatus)
	}
	if n := items(1); n != 3 {
		r.t.Errorf("rule 7: the second's events.bus_items holds %d of the batch's 3 items while its fetches stop", n)
	}
	r.must(1, "SYSTEM START FETCHES events.bus_items")
	r.until("events.bus_items complete on both replicas", time.Minute, func() (bool, string) {
		return items(0) == 3 && items(1) == 3, fmt.Sprintf("first %d, second %d", items(0), items(1))
	})
	r.note("with materialized_views_ignore_errors 1 in the profile, the bus quorum inserts answered codes %v, the second's bus_items held the batch by rule 7 while its fetches stopped, and both hold it after", slices.Sorted(maps.Keys(codes)))
}

// markWithoutQuorum: the second stays up and active but fetches no events.bus part, and the writer
// reaches the first alone, so every bus quorum through the first fails with Code 319 and rule 7
// stores five batches on the first alone, while the marks and gaps still replicate. The fetches
// are stopped per server, since a DETACH in a Replicated database reaches every replica. The
// control (blocked false) starts the fetches, the second fetches every part, the first is killed,
// and a writer starts on the second: every message is on the second or in a gap there. The blocked
// form, N5 itself, is fake-only (the fakes' twin blocks one named part while the writer keeps
// running past it): here it makes the oldest batch's fetch fail with the failpoint, then skips,
// naming what the server did, since replicated_queue_fail_next_entry fires once and the queue
// retries the fetch within seconds, so no one part stays blocked.
func (r *liveRig) markWithoutQuorum(blocked bool) {
	r.fresh("mark-without-quorum")
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.stopMerges()
	r.must(1, "SYSTEM STOP FETCHES events.bus")
	r.relays[1].retarget("")
	var batches [][]liveMsg
	for b := range 5 {
		batch := r.publish(fmt.Sprintf("batch%d", b+1), 1, fetchBatch)
		r.waitStored(0, batch, 2*time.Minute)
		batches = append(batches, batch)
	}
	r.killWriters()
	r.attach(1)
	for _, table := range liveTables {
		if table != "bus" {
			r.must(1, "SYSTEM STOP MERGES events."+table)
		}
	}
	// Merges stay stopped, so a merge entry never takes the failpoint and is left queued.
	r.until("the second's queues of the other tables fetched", 2*time.Minute, func() (bool, string) {
		left := r.must(1, "SELECT count() FROM system.replication_queue WHERE database = 'events' AND table != 'bus' AND type NOT IN ('MERGE_PARTS', 'MUTATE_PART')")
		return left == "0", left + " entries left"
	})
	part := ""
	if blocked {
		r.must(1, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
	}
	r.must(1, "SYSTEM START FETCHES events.bus")
	if blocked {
		part = r.waitInjected(1)
		r.must(1, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
		rows := r.must(0, fmt.Sprintf("SELECT min(stream_seq), max(stream_seq) FROM events.bus WHERE _part = %s FORMAT TabSeparated", quote(part)))
		if want := fmt.Sprintf("%d\t%d", batches[0][0].seq, batches[0][fetchBatch-1].seq); rows != want {
			r.t.Fatalf("the failed fetch is of part %s, holding sequences %q, want the oldest batch's %q, three batches and more below the newest: the case judges nothing", part, rows, want)
		}
	}
	// Only fetches count: a merge the second's queue holds over the part whose fetch failed waits
	// for that part, and never runs.
	r.until("the second's other events.bus fetches done", 2*time.Minute, func() (bool, string) {
		entries := r.must(1, fmt.Sprintf("SELECT groupArray(concat(type, ' ', new_part_name)) FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND new_part_name != %s", quote(part)))
		left := r.must(1, fmt.Sprintf("SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND type = 'GET_PART' AND new_part_name != %s", quote(part)))
		return left == "0" && len(r.unheld(1, batches[4])) == 0, fmt.Sprintf("%s fetches left; the other events.bus entries: %s", left, entries)
	})
	if blocked {
		// The skip comes before the kill, so the next case finds both replicas running: a killed
		// replica restarted on a loaded host did not answer again within five minutes.
		missing := r.unheld(1, batches[0])
		r.skip("N5's live form is fake-only: the second's fetch of part %s, the oldest batch's, failed once by replicated_queue_fail_next_entry, which fires once and turns itself off; the second held %d of that batch's %d messages itself once its other fetches were done, the queue having retried the fetch, so no one part stays blocked while the second fetches the rest", part, fetchBatch-len(missing), fetchBatch)
	}
	r.killReplica(0)
	r.startWriter("writer-on-the-second", writerOpts{})
	after := r.publish("after", 1, 3)
	r.waitStored(1, after, 2*time.Minute)
	if missing := r.lacking(1, slices.Concat(early, slices.Concat(batches...), after)); len(missing) > 0 {
		r.t.Fatalf("the second lacks %s", sample(missing))
	}
	r.startReplica(0)
	r.note("the second fetched every part of the five batches rule 7 stored on the first alone; the writer on the second holds every message")
}

// replicaDown: one replica down for ten minutes under the production load: no round goes back to
// setup for the replica read, every message is stored within the bound on the first, and no mark
// lands; once it is back, marks resume and it holds every message. Control (down false): both up
// for two minutes, marks landing.
func (r *liveRig) replicaDown(down bool) {
	r.fresh("replica-down")
	w := r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	spell := 2 * time.Minute
	if down {
		spell = 10 * time.Minute
		r.stopReplica(1)
	}
	stopped := time.Now()
	setups := func() int { return w.log.count(setupRunsNextLog) }
	var steps []timedStep
	for at := 10 * time.Second; at < spell; at += 10 * time.Second {
		steps = append(steps, timedStep{at: at, do: func() {
			if n := setups(); n > 0 {
				r.t.Fatalf("the writer went back to setup %d times with a replica down", n)
			}
		}})
	}
	msgs := r.publishFor("down", productionRate, spell, 0, steps...)
	if n := setups(); n > 0 {
		r.t.Fatalf("the writer went back to setup %d times with a replica down", n)
	}
	marks := r.marksAfter(0, stopped.Add(10*time.Second))
	if down {
		if marks > 0 {
			r.t.Fatalf("%d marks landed while a listed replica was down", marks)
		}
		r.startReplica(1)
		resumed := time.Now()
		r.until("marks to resume", 2*time.Minute, func() (bool, string) { return r.marksAfter(0, resumed) > 0, "no mark yet" })
		r.waitStored(1, msgs, 5*time.Minute)
		r.note("the second down %s: the writer never went back to setup, stored every message on the first within the bound and landed no mark; marks resumed once it was back, and it holds all %d messages", spell, len(msgs))
		return
	}
	if marks == 0 {
		r.t.Fatal("no mark landed with both replicas up: the case judges nothing")
	}
	r.note("both replicas up for %s: no setup, %d marks landed", spell, marks)
}

// replicaReadRefused: SELECT on system.replicas is refused to the writer's user for five minutes
// under the production load: every message is stored, and no mark lands during the refusal; marks
// resume with the grant back. Control (refused false): the grant in place, marks keep landing.
func (r *liveRig) replicaReadRefused(refused bool) {
	r.fresh("replica-read-refused")
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	spell := time.Minute
	if refused {
		spell = 5 * time.Minute
		r.onRunning("REVOKE SELECT ON system.replicas FROM " + writerUser)
	}
	revoked := time.Now()
	// A round whose replica read came just before the revoke can still append its mark.
	grace := revoked.Add(15 * time.Second)
	check := timedStep{at: 20 * time.Second, do: func() {
		if n := r.marksAfter(0, grace); refused && n > 0 {
			r.t.Fatalf("%d marks landed while the replica read was refused", n)
		}
	}}
	var steps []timedStep
	for at := 20 * time.Second; at < spell; at += 10 * time.Second {
		step := check
		step.at = at
		steps = append(steps, step)
	}
	msgs := r.publishFor("refused", productionRate, spell, 0, steps...)
	marks := r.marksAfter(0, grace)
	if !refused {
		if marks == 0 {
			r.t.Fatal("no mark landed with the grant in place: the case judges nothing")
		}
		r.note("the grant in place for %s: %d marks landed", spell, marks)
		return
	}
	if marks > 0 {
		r.t.Fatalf("%d marks landed while the replica read was refused", marks)
	}
	r.onRunning("GRANT SELECT ON system.replicas TO " + writerUser)
	granted := time.Now()
	r.until("marks to resume", 2*time.Minute, func() (bool, string) { return r.marksAfter(0, granted) > 0, "no mark yet" })
	r.waitStored(1, msgs, 2*time.Minute)
	r.note("the replica read refused %s: every one of %d messages stored, no mark landed; marks resumed with the grant", spell, len(msgs))
}

// createdOfAnAnchor: the anchored sequence is p, the newest mark's through, and it ends deleted
// after a same-id restore refilled it. Running: the writer is frozen (SIGSTOP) before the restore
// to 2, new messages fill 3..7 past p = 6, the new message at 6 is deleted, the writer is resumed.
// Stopped: the writer is stopped before the restore and started after the delete. In each the
// writer records the restore and reads the new messages at 3..5. Control: the delete at 6 with no
// restore, where the writer records none and goes on.
func (r *liveRig) createdOfAnAnchor(form string) {
	r.fresh("anchor-created-" + form)
	w := r.startWriter("writer", writerOpts{})
	old := r.publish("old", 1, 2)
	r.waitMarkThrough(0, old[1].seq, time.Minute)
	at2 := r.snapshot()
	old = append(old, r.publish("old", 3, 6)...)
	r.waitStored(0, old, time.Minute)
	if m := r.waitMarkThrough(0, 6, time.Minute); m.through != 6 {
		r.t.Fatalf("the newest mark is through %d, want 6", m.through)
	}
	if form == "control" {
		if err := r.js.DeleteMsg(streamName, 6); err != nil {
			r.t.Fatal(err)
		}
		next := r.publish("next", 7, 7)
		r.waitStored(0, next, time.Minute)
		r.waitMarkThrough(0, next[0].seq, time.Minute)
		for _, g := range r.gapsOf(0, r.key()) {
			if strings.HasPrefix(g.reason, reasonRestored) {
				r.t.Fatalf("a restore recorded with no restore: %s", describeGaps([]gapRow{g}))
			}
		}
		if missing := r.lacking(0, old); len(missing) > 0 {
			r.t.Fatalf("lacks %s", sample(missing))
		}
		r.note("the message at p = 6 deleted with no restore: no restore recorded, the next message stored")
		return
	}
	switch form {
	case "running":
		w.freeze()
	case "stopped":
		w.stop()
	}
	r.restore(at2)
	news := r.publish("new", 3, 7)
	if news[0].seq != 3 || news[4].seq != 7 {
		r.t.Fatalf("the new messages took sequences %d..%d, want 3..7", news[0].seq, news[4].seq)
	}
	if err := r.js.DeleteMsg(streamName, 6); err != nil {
		r.t.Fatal(err)
	}
	switch form {
	case "running":
		w.thaw()
	case "stopped":
		r.startWriter("writer-after-the-delete", writerOpts{})
	}
	kept := append(slices.Clone(news[:3]), news[4])
	r.waitStored(0, kept, time.Minute)
	var restored []gapRow
	for _, g := range r.gapsOf(0, r.key()) {
		if strings.HasPrefix(g.reason, reasonRestored) && g.first <= 3 && g.last >= 6 {
			restored = append(restored, g)
		}
	}
	if len(restored) == 0 {
		r.t.Fatalf("no restore recorded over 3..6: gaps %s", describeGaps(r.gapsOf(0, r.key())))
	}
	if missing := r.lacking(0, slices.Concat(old, news[:3], news[4:])); len(missing) > 0 {
		r.t.Fatalf("lacks %s", sample(missing))
	}
	r.note("%s: the restore recorded as %s, and new-3..5 and new-7 at the reused sequences stored", form, describeGaps(restored))
}

// twoWritersAcrossAStreamRestore: writer B reads old 3..12 and is held before its insert and
// frozen; the stream is restored under its id to 2 with writer A frozen too; new 3..8 follow and A,
// resumed, stores them; B resumes, inserts its read and goes back to setup; new 9..12 follow; both
// stop, and a cold start finds every new message stored and nothing lost.
func (r *liveRig) twoWritersAcrossAStreamRestore() {
	r.fresh("two-writers")
	a := r.startWriter("writer-a", writerOpts{})
	b := r.startWriter("writer-b", writerOpts{hold: "round:bus:rows>=10"})
	first := r.publish("m", 1, 2)
	r.until("both writers marked through 2", time.Minute, func() (bool, string) {
		n := r.must(0, fmt.Sprintf("SELECT uniqExact(writer) FROM events.writer_marks FINAL WHERE stream = %s AND through >= 2", quote(r.key())))
		return n == "2", n + " writers"
	})
	at2 := r.snapshot()
	b.freeze()
	old := r.publish("old", 3, 12)
	b.thaw()
	r.waitHeld(b)
	r.waitMarkThrough(0, old[9].seq, time.Minute)
	b.freeze()
	a.freeze()
	r.restore(at2)
	news := r.publish("new", 3, 8)
	a.thaw()
	r.waitStored(0, news, time.Minute)
	b.release()
	b.thaw()
	r.waitFor("writer B back to setup after its insert", time.Minute, func() bool { return b.log.has(setupRunsNextLog) })
	news = append(news, r.publish("new", 9, 12)...)
	r.waitStored(0, news, time.Minute)
	r.waitMarkThrough(0, news[len(news)-1].seq, time.Minute)
	a.stop()
	b.stop()
	r.startWriter("cold-start", writerOpts{})
	after := r.publish("after", 13, 13)
	r.waitStored(0, after, time.Minute)
	r.waitMarkThrough(0, after[0].seq, time.Minute)
	for i := range 2 {
		if missing := r.lacking(i, slices.Concat(first, old, news, after)); len(missing) > 0 {
			r.t.Fatalf("the %s replica lacks %s", liveServices[i], sample(missing))
		}
	}
	r.note("writer B held before inserting old 3..12 and frozen across the restore; A stored new 3..8; B inserted and went back to setup; after a cold start new 3..12 are all stored and nothing is lost")
}

// TestLiveRates measures R and P as the plan's burst case states, then runs the cases sized from R:
// the burst, the tail's restart in both forms, a restore during a catch-up, setups during a tail,
// and their controls.
func TestLiveRates(t *testing.T) {
	r := newLiveRig(t)
	if text := os.Getenv("EVENTSTORE_RATE_R"); text != "" {
		rate, err := strconv.ParseFloat(text, 64)
		if err != nil || rate <= 0 {
			t.Fatalf("EVENTSTORE_RATE_R %q is no rate", text)
		}
		r.rate = rate
		t.Logf("R = %.0f a second, as EVENTSTORE_RATE_R names it", rate)
	} else if !r.run("rates", r.measureRates) {
		return
	}
	r.run("burst", func() { r.burst(true) })
	r.run("burst-control", func() { r.burst(false) })
	r.run("catch-up-control", func() { r.catchUp("") })
	r.run("tail-restart-with-quorum", func() { r.catchUp("tail-restart-with-quorum") })
	r.run("tail-restart-without-quorum", func() { r.catchUp("tail-restart-without-quorum") })
	r.run("tail-restart-without-quorum-control", func() { r.catchUp("without-quorum-control") })
	r.run("restore-during-catch-up", func() { r.catchUp("restore-during-catch-up") })
	r.run("setups-during-a-tail", func() { r.catchUp("setups-during-a-tail") })
}

// measureRates measures R, the tail's storing rate, and P, p's catch-up rate: 2,560 messages
// seeded with the writer stopped, so its start leaves p behind and the tail starts at L; 100,000
// published at 10,000 a second or more; R from the first tail round that reads one of them to the
// tail round that brings q to the last, with p's catch-up running throughout; then P, the messages
// p still had to read, over the time until p reaches q. A run where p reaches q first is void and
// runs again. The run fails when P is below the floor.
func (r *liveRig) measureRates() {
	for attempt := 1; attempt <= 3; attempt++ {
		r.fresh(fmt.Sprintf("rates-%d", attempt))
		seed, _ := r.publishFast("seed", 0, burstSeed)
		seedLast := seed[len(seed)-1].seq
		var firstRead atomic.Int64
		w, stop := r.inProcessWriter(hooks{beforeGet: func(_ context.Context, at getPoint) {
			if at.loop == loopTail && at.seq > seedLast {
				firstRead.CompareAndSwap(0, time.Now().UnixNano())
			}
		}})
		// The burst starts the moment setup starts the tail at the seed's last sequence: an idle
		// tail waits up to tailPace between rounds, and p, behind by the seed alone, may reach q
		// first, which voids the run.
		for tailAt := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
			if v := w.view(); v.tail.running && v.tail.q == seedLast {
				break
			}
			if time.Now().After(tailAt) {
				r.t.Fatalf("no tail at the seed's last sequence %d a minute after the start: %+v", seedLast, w.view().tail)
			}
		}
		loadBefore := hostLoad()
		msgs, published := r.publishFast("burst", 0, burstSize)
		if published < burstPublishFloor {
			r.t.Fatalf("the burst published at %.0f a second, below the %d the measurement needs", published, burstPublishFloor)
		}
		last := msgs[len(msgs)-1].seq
		var tailDone time.Time
		var pAt uint64
		void := false
		deadline := time.Now().Add(30 * time.Minute)
		for {
			v := w.view()
			if v.tail.q >= last {
				tailDone, pAt = time.Now(), v.p
				break
			}
			if !v.tail.running || v.p >= v.tail.q {
				void = true
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("the tail did not reach %d in 30 minutes: %+v", last, v.tail)
			}
			time.Sleep(2 * time.Millisecond)
		}
		loadAtR := hostLoad()
		if void {
			stop()
			r.note("attempt %d void: p reached q before the tail read the burst's last message (load %s)", attempt, loadAtR)
			continue
		}
		started := time.Unix(0, firstRead.Load())
		rateR := float64(burstSize) / tailDone.Sub(started).Seconds()
		for w.view().p < last {
			if time.Now().After(deadline) {
				r.t.Fatalf("p did not reach %d in 30 minutes: p %d", last, w.view().p)
			}
			time.Sleep(2 * time.Millisecond)
		}
		pDone := time.Now()
		stop()
		rateP := float64(last-pAt) / pDone.Sub(tailDone).Seconds()
		r.rate = rateR
		r.note("attempt %d: the burst published at %.0f a second; R = %.0f a second (%d messages in %s, from the first tail read of one of them to q at %d); P = %.0f a second (%d messages p still had to read in %s); host load %s before the burst, %s at R's end, %s at P's end",
			attempt, published, rateR, burstSize, tailDone.Sub(started).Round(time.Millisecond), last, rateP, last-pAt, pDone.Sub(tailDone).Round(time.Millisecond), loadBefore, loadAtR, hostLoad())
		if rateP < floorP {
			r.t.Errorf("P = %.0f a second, below the floor of %d", rateP, floorP)
		}
		return
	}
	r.t.Fatal("three attempts in a row were void")
}

// backlogFor is the cases' backlog, 2 × 60 × R.
func backlogFor(rate float64) int { return int(math.Ceil(2 * 60 * rate)) }

// waitWriterOn waits until the writer has run setup: its start mark landed, or, without quorum,
// rule 7 stored a backlog row on replica i.
func (r *liveRig) waitWriterOn(i int, quorum bool, backlog []liveMsg) {
	r.t.Helper()
	r.until("the writer past its setup", 2*time.Minute, func() (bool, string) {
		if quorum {
			_, ok := r.newestMark(i)
			return ok, "no mark yet"
		}
		return len(r.storedIDs(i, backlog[0].tag)) > 0, "no backlog row yet"
	})
}

// burst is the plan's burst case: a backlog of 2 × 60 × R seeded with p behind it, quorum working,
// and publishing at R/2 for ten minutes; each message published during the run is stored within
// 60 s. Control (backlog false): the same publish rate with p already at L.
func (r *liveRig) burst(backlog bool) {
	rate := r.rate
	r.fresh("burst")
	var seeded []liveMsg
	if backlog {
		var published float64
		seeded, published = r.publishFast("old", 0, backlogFor(rate))
		r.note("R = %.0f: %d messages seeded with the writer stopped, at %.0f a second", rate, len(seeded), published)
	}
	r.startWriter("writer", writerOpts{})
	r.waitWriterOn(0, true, seeded)
	r.publishFor("new", rate/2, burstRun, 0)
}

// catchUp runs the cases sized from R with a backlog of 2 × 60 × R seeded with the writer stopped
// and publishing at R/2 once the writer runs:
//   - "" (the control of the next three): no event.
//   - tail-restart-with-quorum: the stream restored under its id below the tail's q, so the tail's
//     anchor changes; the new messages at the reused sequences and after are stored within 60 s.
//   - tail-restart-without-quorum: the same with the second replica down from before the writer
//     starts, so no quorum holds across the change; stored within 60 s on the first.
//   - without-quorum-control: the second down, no restore.
//   - restore-during-catch-up: the restore point within one batch below the old q, with p at
//     least 2 × 60 × R below it.
//   - setups-during-a-tail: two ClickHouse errors send the writer to setup with the stream
//     unchanged (SELECT on events.* revoked for a few seconds, twice).
func (r *liveRig) catchUp(form string) {
	rate := r.rate
	backlog := backlogFor(rate)
	r.fresh("catch-up-" + form)
	quorum := form != "tail-restart-without-quorum" && form != "without-quorum-control"
	var restoreAt int
	switch form {
	case "tail-restart-with-quorum", "tail-restart-without-quorum":
		restoreAt = backlog - 1000
	case "restore-during-catch-up":
		restoreAt = backlog + int(20*rate)
		backlog = restoreAt + 200
	}
	var seeded []liveMsg
	var at testnats.StreamSnapshot
	if restoreAt > 0 {
		below, _ := r.publishFast("old", 0, restoreAt)
		at = r.snapshot()
		above, _ := r.publishFast("old", restoreAt, backlog-restoreAt)
		seeded = append(below, above...)
	} else {
		seeded, _ = r.publishFast("old", 0, backlog)
	}
	r.note("R = %.0f: %d messages seeded with the writer stopped; restore point %d", rate, len(seeded), restoreAt)
	replica := 0
	if !quorum {
		r.stopReplica(1)
	}
	w := r.startWriter("writer", writerOpts{})
	r.waitWriterOn(replica, quorum, seeded)
	var steps []timedStep
	switch form {
	case "tail-restart-with-quorum", "tail-restart-without-quorum", "restore-during-catch-up":
		if form == "restore-during-catch-up" {
			if m, ok := r.newestMark(0); ok && uint64(restoreAt)-min(m.through, uint64(restoreAt)) < uint64(backlogFor(rate)) {
				r.t.Fatalf("p is at %d, less than 2 × 60 × R below the restore point %d: the case judges nothing", m.through, restoreAt)
			}
		}
		r.restore(at)
	case "setups-during-a-tail":
		for _, at := range []time.Duration{30 * time.Second, 90 * time.Second} {
			steps = append(steps, timedStep{at: at, do: func() {
				setups := w.log.count(setupRunsNextLog)
				r.onRunning("REVOKE SELECT ON events.* FROM " + writerUser)
				r.waitFor("the writer back to setup", time.Minute, func() bool { return w.log.count(setupRunsNextLog) > setups })
				time.Sleep(3 * time.Second)
				r.onRunning("GRANT SELECT ON events.* TO " + writerUser)
			}})
		}
	}
	r.publishFor("new", rate/2, sizedRun, replica, steps...)
	if form == "setups-during-a-tail" {
		if n := w.log.count(setupRunsNextLog); n < 2 {
			r.t.Fatalf("the writer went back to setup %d times, want 2", n)
		}
	}
	if !quorum {
		r.startReplica(1)
	}
}
