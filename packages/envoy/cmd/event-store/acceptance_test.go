//go:build eventstorelive

// The live acceptance of the writer on quorum marks. It runs the writer against a real nats-server,
// whose writer login holds exactly natsgrant.EventStore, and the two-replica ClickHouse of
// testdata/compose.yaml, loaded with the store's own schema (testdata/events_0001_bus.sql), with the
// writer's ClickHouse user holding exactly its grants.
// testdata/run-live.sh starts the stack and runs these tests. Every case starts from empty tables
// and a stream of its own, so each runs alone under -run; the cases sized from R run after the
// measurement of R, or with R named in EVENTSTORE_RATE_R.

package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestLiveStatements: the schema the stack loads, the writer's grants, and every statement the
// writer sends, each run once as the writer's user against the real store.
func TestLiveStatements(t *testing.T) {
	r := newLiveRig(t)
	r.run("schema", r.schemaCase)
	r.run("grants", r.grantsCase)
	r.run("statements", r.statementsCase)
}

// schemaCase: each replica holds the events database as a Replicated database, and in it every
// table of the fakes, writer_marks included, as the fakes read it from the store's schema file,
// replicated, with the marks table's TTL.
func (r *liveRig) schemaCase() {
	r.fresh("schema")
	for i := range 2 {
		if engine := r.must(i, "SELECT engine FROM system.databases WHERE name = 'events'"); engine != "Replicated" {
			r.t.Fatalf("the %s replica's events database has the engine %q, want Replicated", liveServices[i], engine)
		}
		engines := r.must(i, "SELECT name, engine FROM system.tables WHERE database = 'events' AND name IN ('bus', 'gaps', 'writer_marks', 'bus_items', 'bus_items_mv') ORDER BY name FORMAT TabSeparated")
		want := "bus\tReplicatedReplacingMergeTree\nbus_items\tReplicatedReplacingMergeTree\nbus_items_mv\tMaterializedView\ngaps\tReplicatedReplacingMergeTree\nwriter_marks\tReplicatedReplacingMergeTree"
		if engines != want {
			r.t.Fatalf("the %s replica's events tables are\n%s\nwant\n%s", liveServices[i], engines, want)
		}
		for _, name := range fakeTableNames {
			if held := r.heldTable(i, name); !reflect.DeepEqual(held, fakeSchema[name]) {
				r.t.Fatalf("the %s replica holds events.%s as %+v; the fakes read it from %s as %+v", liveServices[i], name, held, fakeSchemaFile, fakeSchema[name])
			}
		}
		if ttl := r.must(i, "SELECT countIf(position(create_table_query, 'TTL toDateTime(at) + toIntervalDay(30)') > 0) FROM system.tables WHERE database = 'events' AND name = 'writer_marks'"); ttl != "1" {
			r.t.Fatalf("the %s replica's events.writer_marks has no 30-day TTL on at: %s", liveServices[i], r.must(i, "SELECT create_table_query FROM system.tables WHERE database = 'events' AND name = 'writer_marks'"))
		}
		active := r.must(i, "SELECT table, replica_is_active['first'], replica_is_active['second'] FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items') ORDER BY table FORMAT TabSeparated")
		if active != "bus\t1\t1\nbus_items\t1\t1\ngaps\t1\t1\nwriter_marks\t1\t1" {
			r.t.Fatalf("Keeper's replicas as the %s replica reads them: %q, want first and second active for each table", liveServices[i], active)
		}
	}
	r.note("both replicas hold bus, gaps, writer_marks and bus_items as the fakes read them from %s, each replicated with first and second active, and writer_marks with its 30-day TTL", fakeSchemaFile)
}

// liveTTL is a TTL clause as ClickHouse writes it in create_table_query.
var liveTTL = regexp.MustCompile(`TTL toDateTime\((\w+)\) \+ toInterval(Second|Minute|Hour|Day)\((\d+)\)`)

// heldTable is events.name as replica i holds it, in the fakes' model: its columns from
// system.columns, and its sorting key and TTL from system.tables.
func (r *liveRig) heldTable(i int, name string) *fakeTable {
	r.t.Helper()
	table := &fakeTable{name: name}
	columns := r.must(i, "SELECT name, type, default_kind FROM system.columns WHERE database = 'events' AND table = '"+name+"' ORDER BY position FORMAT JSONEachRow")
	for line := range strings.SplitSeq(columns, "\n") {
		var held struct {
			Name        string `json:"name"`
			Type        string `json:"type"`
			DefaultKind string `json:"default_kind"`
		}
		if err := json.Unmarshal([]byte(line), &held); err != nil {
			r.t.Fatalf("the %s replica's columns of events.%s: %v: %s", liveServices[i], name, err, line)
		}
		column := fakeColumn{name: held.Name, materialized: held.DefaultKind == "MATERIALIZED"}
		var err error
		if column.kind, column.digits, err = fakeKindOf(held.Type); err != nil {
			r.t.Fatalf("the %s replica's events.%s.%s: %v", liveServices[i], name, held.Name, err)
		}
		table.columns = append(table.columns, column)
	}
	var held struct {
		SortingKey string `json:"sorting_key"`
		Statement  string `json:"create_table_query"`
	}
	answer := r.must(i, "SELECT sorting_key, create_table_query FROM system.tables WHERE database = 'events' AND name = '"+name+"' FORMAT JSONEachRow")
	if err := json.Unmarshal([]byte(answer), &held); err != nil {
		r.t.Fatalf("the %s replica's events.%s in system.tables: %v: %s", liveServices[i], name, err, answer)
	}
	table.orderBy = strings.Split(held.SortingKey, ", ")
	if match := liveTTL.FindStringSubmatch(held.Statement); match != nil {
		n, _ := strconv.Atoi(match[3])
		unit := map[string]time.Duration{"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour, "Day": 24 * time.Hour}[match[2]]
		table.ttlColumn, table.ttl = match[1], time.Duration(n)*unit
	}
	return table
}

// grantDiff is how SHOW GRANTS for the writer's user on replica i differs from writerGrants, "" for
// no difference.
func (r *liveRig) grantDiff(i int) string {
	r.t.Helper()
	shown := strings.Split(r.must(i, "SHOW GRANTS FOR "+writerUser+" FORMAT TabSeparated"), "\n")
	var extra, absent []string
	for _, grant := range shown {
		if !slices.Contains(writerGrants, grant) {
			extra = append(extra, grant)
		}
	}
	for _, grant := range writerGrants {
		if !slices.Contains(shown, grant) {
			absent = append(absent, grant)
		}
	}
	if len(extra) == 0 && len(absent) == 0 {
		return ""
	}
	return fmt.Sprintf("granted beyond the plan: %q; the plan's grants absent: %q", extra, absent)
}

// grantsCase: the writer's user holds exactly the plan's grants; each grant a statement of the
// writer needs refuses that statement (Code 497) without it; and the writer itself, without one,
// stores nothing until the grant is back.
func (r *liveRig) grantsCase() {
	r.fresh("grants")
	for i := range 2 {
		if diff := r.grantDiff(i); diff != "" {
			r.t.Fatalf("on the %s replica, %s", liveServices[i], diff)
		}
	}
	r.must(0, "GRANT SELECT ON system.parts TO "+writerUser)
	if r.grantDiff(0) == "" {
		r.t.Fatal("control: a grant beyond the plan's went unseen")
	}
	r.must(0, "REVOKE SELECT ON system.parts FROM "+writerUser)
	r.note("SHOW GRANTS FOR %s on both replicas is exactly %q (control: one grant more is seen)", writerUser, writerGrants)

	ch := r.writerClickhouse(0, 1)
	ctx := context.Background()
	gaps, err := gapsBody([]gapRow{{stream: r.key(), first: 1, last: 1, reason: reasonExpired + endingCountUnknown}})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, need := range []struct {
		grant string
		run   func() error
	}{
		{"INSERT ON events.*", func() error { return ch.insertQuorum(ctx, "gaps", gaps, 2) }},
		{"SELECT ON events.*", func() error {
			_, err := ch.query(ctx, throughsStatement, url.Values{"param_key": {paramText(r.key())}})
			return err
		}},
		{"SELECT ON system.replicas", func() error {
			_, err := ch.query(ctx, replicaReadStatement, nil)
			return err
		}},
	} {
		r.onRunning("REVOKE " + need.grant + " FROM " + writerUser)
		refused := need.run()
		r.onRunning("GRANT " + need.grant + " TO " + writerUser)
		if code := exceptionCode(refused); code != codeAccessDenied {
			r.t.Fatalf("without %s the writer's statement answered %v (Code %d), want Code %d", need.grant, refused, code, codeAccessDenied)
		}
		if err := need.run(); err != nil {
			r.t.Fatalf("with %s the writer's statement failed: %v", need.grant, err)
		}
		r.note("without %s the writer's statement is refused with Code %d; with it, it answers", need.grant, codeAccessDenied)
	}

	r.onRunning("REVOKE SELECT ON events.* FROM " + writerUser)
	w := r.startWriter("writer", writerOpts{})
	msgs := r.publish("grant", 1, 1)
	r.waitFor("the writer's setup refused with Code 497", time.Minute, func() bool { return w.log.has("Code: 497") })
	if stored := r.storedIDs(0, "grant"); len(stored) != 0 {
		r.t.Fatalf("the writer stored %v while its user lacked SELECT on events.*", stored)
	}
	r.onRunning("GRANT SELECT ON events.* TO " + writerUser)
	r.waitStored(0, msgs, time.Minute)
	r.note("without SELECT ON events.* the writer's setup failed with Code %d and stored nothing; with the grant back it stored the message", codeAccessDenied)
}

// statementsCase runs every statement the writer sends once against the real store as the
// writer's user, through the writer's own code, each with an answer to read; then the server's
// query log shows each answered without an exception.
func (r *liveRig) statementsCase() {
	r.fresh("statements")
	began := time.Now().Add(-2 * time.Second)
	ctx := context.Background()
	ch := r.writerClickhouse(0, 1)
	w := newWriter(natsStream{name: streamName}, captureFilters, ch, defaultTiming())
	key, other := r.key(), streamKey(streamName, r.id+"-before")
	at := time.Now().UTC().Truncate(time.Millisecond)
	row := busRow{seq: 1, subject: liveSubjects[0], at: at, raw: []byte(`{"id":"statements-00000001"}`)}
	row.key = messageKey(row.subject, row.at, row.raw)
	gap := gapRow{stream: key, first: 2, last: 3, reason: reasonExpired + endingCountUnknown}
	var marks []mark
	for through := uint64(1); through <= 600; through++ {
		marks = append(marks, mark{stream: key, filters: w.filterList, through: through, created: at, seen: through, canaries: []string{row.key, gapCanary(gap)}, prevCanaries: []string{}, writer: "statements", at: at.Add(time.Duration(through) * time.Millisecond)})
	}
	marks = append(marks, mark{stream: other, filters: w.filterList, through: 7, created: at, seen: 9, canaries: []string{}, prevCanaries: []string{}, writer: "statements", at: at})

	bus := busBody(nil, []busRow{row})
	gaps, err := gapsBody([]gapRow{gap})
	if err != nil {
		r.t.Fatal(err)
	}
	marksText, err := marksBody(marks)
	if err != nil {
		r.t.Fatal(err)
	}
	for table, body := range map[string][]byte{"bus": bus, "gaps": gaps, "writer_marks": marksText} {
		if err := ch.insertQuorum(ctx, table, body, 2); err != nil {
			r.t.Fatalf("the quorum insert into events.%s: %v", table, err)
		}
	}
	for table, body := range map[string][]byte{"bus": bus, "gaps": gaps} {
		if stored, err := ch.insertEach(ctx, table, body); err != nil || stored != 2 {
			r.t.Fatalf("rule 7's insert into events.%s reached %d addresses: %v", table, stored, err)
		}
	}
	for i := range 2 {
		if err := ch.identify(ctx, i); err != nil {
			r.t.Fatalf("identify address %d: %v", i, err)
		}
		if id := ch.identity(i); id.macro != liveServices[i] || id.display == "" {
			r.t.Fatalf("address %d answered macro %q under display name %q, want %q and a name", i, id.macro, id.display, liveServices[i])
		}
	}
	read, err := ch.readReplicas(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, table := range liveTables {
		if !read[table]["first"] || !read[table]["second"] {
			r.t.Fatalf("the replica read shows %v for events.%s, want first and second active", read[table], table)
		}
	}
	if q := ch.quorum(read); q != 2 {
		r.t.Fatalf("insert_quorum from the replica read = %d, want 2", q)
	}
	pages, throughs := 0, 0
	if err := w.walk(ctx, key, func(page []throughMarks) (bool, error) {
		pages++
		for _, at := range page {
			throughs++
			if len(at.marks) != 1 {
				return true, fmt.Errorf("through %d holds %d marks, want 1", at.through, len(at.marks))
			}
		}
		return false, nil
	}); err != nil {
		r.t.Fatal(err)
	}
	if pages != 2 || throughs != 600 {
		r.t.Fatalf("the walk read %d throughs in %d pages, want 600 in 2 (512 and the rest below it)", throughs, pages)
	}
	newest, err := w.newestMark(ctx, key)
	if err != nil || newest == nil || newest.through != 600 {
		r.t.Fatalf("the newest mark is %+v (%v), want through 600", newest, err)
	}
	newer, err := w.highestSeenAfter(ctx, key, marks[0].at)
	if err != nil || newer == nil || newer.seen != 600 {
		r.t.Fatalf("the mark of highest seen newer than the first is %+v (%v), want seen 600", newer, err)
	}
	keys, err := w.readKeys(ctx)
	if err != nil || len(keys) != 2 || keys[0].key != key || keys[0].seen != 600 || keys[1].key != other || keys[1].seen != 9 {
		r.t.Fatalf("the keys of the marks are %+v (%v), want %s seen 600 and %s seen 9", keys, err, key, other)
	}
	present, err := w.newCanaryLookups().all(ctx, []string{row.key, gapCanary(gap)})
	if err != nil || !present {
		r.t.Fatalf("the canary lookups of a stored row and gap answered %t, %v", present, err)
	}
	absent, err := w.newCanaryLookups().all(ctx, []string{strings.Repeat("0", 64), gapCanary(gapRow{stream: key, first: 4, last: 4, reason: gap.reason})})
	if err != nil || absent {
		r.t.Fatalf("control: the canary lookups of a row and a gap no table holds answered %t, %v", absent, err)
	}

	r.onRunning("SYSTEM FLUSH LOGS")
	answered := map[string]int{}
	failed := []string{}
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT type, exception_code, query FROM system.query_log WHERE user = %s AND event_time >= toDateTime(%s, 'UTC') AND type != 'QueryStart' FORMAT JSONEachRow", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		if err := eachLine([]byte(answer), func(line []byte) error {
			var entry struct {
				Type  string `json:"type"`
				Code  int    `json:"exception_code"`
				Query string `json:"query"`
			}
			if err := json.Unmarshal(line, &entry); err != nil {
				return err
			}
			if entry.Code != 0 || entry.Type != "QueryFinish" {
				failed = append(failed, fmt.Sprintf("%s %d %q", entry.Type, entry.Code, entry.Query))
			}
			answered[strings.TrimSpace(entry.Query)]++
			return nil
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	if len(failed) > 0 {
		r.t.Fatalf("the writer's statements met exceptions in the query log: %v", failed)
	}
	// The query log holds each statement as the server formatted it, its parameters in place, so
	// each is found by what its formatting keeps of it.
	logged := []struct {
		statement string
		marks     []string
		not       string
	}{
		{identifyStatement, []string{"SELECT getMacro('replica')"}, ""},
		{replicaReadStatement, []string{"FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items')"}, ""},
		{throughsStatement, []string{"SELECT DISTINCT through FROM events.writer_marks WHERE stream = '", "ORDER BY through DESC LIMIT 512"}, "through <"},
		{throughsBelowStatement, []string{"SELECT DISTINCT through FROM events.writer_marks WHERE (stream = '", "AND (through < _CAST(", "ORDER BY through DESC LIMIT 512"}, ""},
		{marksAtStatement, []string{"SELECT " + markColumns + " FROM events.writer_marks WHERE (stream = '", "AND (through IN _CAST(", "ORDER BY through DESC, at DESC FORMAT JSONEachRow"}, ""},
		{newestMarkStatement, []string{"SELECT " + markColumns + " FROM events.writer_marks WHERE stream = '", "ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow"}, ""},
		{newerSeenStatement, []string{"SELECT " + markColumns + " FROM events.writer_marks WHERE (stream = '", "AND (at > _CAST(", "ORDER BY seen DESC LIMIT 1 FORMAT JSONEachRow"}, ""},
		{keysStatement, []string{"SELECT m.stream AS stream, max(m.seen) AS seen, argMax(m.seen_key, m.seen) AS seen_key FROM events.writer_marks AS m WHERE startsWith(m.stream, '", "GROUP BY m.stream FORMAT JSONEachRow"}, ""},
		{busLookupStatement, []string{"SELECT message_key FROM events.bus WHERE (stream = '", "AND (message_key IN _CAST(["}, ""},
		{gapLookupStatement, []string{"SELECT stream, first_seq, last_seq, reason FROM events.gaps WHERE (stream, first_seq, last_seq, reason) IN _CAST([("}, ""},
		{"INSERT INTO events.bus FORMAT JSONEachRow", []string{"INSERT INTO events.bus FORMAT JSONEachRow"}, ""},
		{"INSERT INTO events.gaps FORMAT JSONEachRow", []string{"INSERT INTO events.gaps FORMAT JSONEachRow"}, ""},
		{"INSERT INTO events.writer_marks FORMAT JSONEachRow", []string{"INSERT INTO events.writer_marks FORMAT JSONEachRow"}, ""},
	}
	queries := slices.Sorted(maps.Keys(answered))
	var unlogged []string
	for _, want := range logged {
		if !slices.ContainsFunc(queries, func(query string) bool {
			for _, mark := range want.marks {
				if !strings.Contains(query, mark) {
					return false
				}
			}
			return want.not == "" || !strings.Contains(query, want.not)
		}) {
			unlogged = append(unlogged, want.statement)
		}
	}
	if len(unlogged) > 0 {
		r.t.Fatalf("the query log holds no finished run of %q; it holds %q", unlogged, queries)
	}
	r.note("every statement of statements.go (%d: the reads, and the inserts into bus, gaps and writer_marks with quorum and under rule 7) ran as %s and answered; the query log of both replicas holds a finished run of each and %d finished queries of the user, none with an exception", len(logged), writerUser, len(queries))
}

// TestLiveNoLoss is the Verification's k-no-loss on the live stack, each fault injected while the
// writer stores a load of noLossRate messages a second: the control's mutant, the two kills, an
// expiry of captured messages while every replica refuses inserts, an expiry of messages the writer
// does not capture, and a replica stopped.
func TestLiveNoLoss(t *testing.T) {
	r := newLiveRig(t)
	r.run("mark-before-insert-control", r.markBeforeInsertControl)
	var w *liveWriter
	if !r.run("kills", func() { w = r.noLossKills() }) {
		return
	}
	if !r.run("uncaptured-expiry", r.uncapturedExpiry) {
		return
	}
	if !r.run("expiry-while-inserts-refused", r.expiryWhileRefused) {
		return
	}
	r.run("replica-stopped", r.replicaStopped)
	if w != nil {
		w.kill()
	}
}

// markBeforeInsertControl is k-no-loss's control: a writer that appends its mark before its
// inserts return and skips the canary check loses the batch a kill interrupts there, in a round of
// its own position; the early mark alone loses nothing, because the mark's canaries are missing.
func (r *liveRig) markBeforeInsertControl() {
	both := r.buildMutant("mark-before-insert-without-canaries", append(slices.Clone(markBeforeInsert), noCanaryCheck...))
	early := r.buildMutant("mark-before-insert", markBeforeInsert)
	for _, form := range []struct {
		name, binary string
		loses        bool
	}{{"the mark before the insert, with no canary check", both, true}, {"the mark before the insert alone", early, false}} {
		r.fresh("no-loss-control")
		killed := r.startWriter("mutant-killed-after-its-early-mark", writerOpts{binary: form.binary, hold: "round:bus:after=writer_marks"})
		pub := r.startPublishing("kill", noLossRate, 1000, nil)
		r.waitHeld(killed)
		killed.kill()
		r.startWriter("mutant", writerOpts{binary: form.binary})
		msgs := pub.wait()
		r.waitMarkThrough(0, r.lastSeq(), 2*time.Minute)
		// This mutant marks before its insert returns, so its last insert can still be running
		// when its newest mark reaches the stream's last sequence: count once the store holds
		// every message or holds no more than it did three reads before.
		var counts []int
		r.until("the mutant's inserts to settle", 2*time.Minute, func() (bool, string) {
			counts = append(counts, len(r.storedIDs(0, "kill")))
			n := len(counts)
			time.Sleep(2 * time.Second)
			return counts[n-1] == len(msgs) || n >= 4 && counts[n-1] == counts[n-4], fmt.Sprint(counts)
		})
		missing := r.lacking(0, msgs)
		switch {
		case form.loses && len(missing) == 0:
			r.t.Fatalf("%s lost nothing across its kill: the check cannot fail", form.name)
		case !form.loses && len(missing) > 0:
			r.t.Fatalf("%s lost %s: a mark whose rows never arrived has missing canaries, so it should lose nothing", form.name, sample(missing))
		}
		r.note("%s, killed after its early mark and before that round's insert returned: %d of the 1,000 messages neither stored nor in a gap once its inserts settled, at stream sequences %s", form.name, len(missing), lostRanges(msgs, missing))
	}
}

// lostRanges is the stream sequences of the messages of msgs that missing names, as ranges.
func lostRanges(msgs []liveMsg, missing []string) string {
	lost := map[string]bool{}
	for _, id := range missing {
		id, _, _ = strings.Cut(id, " ")
		lost[id] = true
	}
	var ranges []string
	var first, last uint64
	for _, m := range msgs {
		if !lost[m.id] {
			continue
		}
		if first != 0 && m.seq == last+1 {
			last = m.seq
			continue
		}
		if first != 0 {
			ranges = append(ranges, fmt.Sprintf("%d-%d", first, last))
		}
		first, last = m.seq, m.seq
	}
	if first != 0 {
		ranges = append(ranges, fmt.Sprintf("%d-%d", first, last))
	}
	return "[" + strings.Join(ranges, " ") + "]"
}

// noLossKills publishes 1,000 messages at noLossRate a second while the writer runs, kills it once
// after it reads a batch and before it inserts, and once after it inserts and before it appends
// that round's mark, starting it again each time. Every message is then read exactly once, each
// row's message_key is the contract's, and no gap row is written.
func (r *liveRig) noLossKills() *liveWriter {
	r.fresh("no-loss")
	first := r.startWriter("killed-before-its-insert", writerOpts{hold: "round:bus"})
	pub := r.startPublishing("kill", noLossRate, 1000, nil)
	r.waitHeld(first)
	first.kill()
	r.note("killed after reading a batch and before its insert, at stream sequence %d of the 1,000 publishing", r.lastSeq())
	second := r.startWriter("killed-before-its-mark", writerOpts{hold: "round:writer_marks:after=bus"})
	r.waitHeld(second)
	stored := len(r.storedIDs(0, "kill"))
	if stored == 0 {
		r.t.Fatal("the round before the second kill stored nothing: the kill tests nothing")
	}
	second.kill()
	r.note("killed after its round's insert (%d messages stored) and before that round's mark, at stream sequence %d", stored, r.lastSeq())
	w := r.startWriter("writer", writerOpts{})
	msgs := pub.wait()
	binary := liveMsg{tag: "binary", id: "binary", subject: liveSubjects[0], data: []byte{0, 0xff, '\n', '"', '\\'}, key: r.key(), sent: time.Now()}
	ack, err := r.js.Publish(binary.subject, binary.data)
	if err != nil {
		r.t.Fatal(err)
	}
	binary.seq = ack.Sequence
	r.waitStored(0, msgs, 2*time.Minute)
	r.waitMarkThrough(0, binary.seq, time.Minute)
	counts := r.storedIDs(0, "kill")
	for _, m := range msgs {
		if counts[m.id] != 1 {
			r.t.Fatalf("%s is read %d times, want once", m.id, counts[m.id])
		}
	}
	keys := map[string][2]string{}
	answer := r.must(0, fmt.Sprintf("SELECT JSONExtractString(raw, 'id'), message_key, toString(toUnixTimestamp64Nano(published_at)) FROM events.bus FINAL WHERE stream = %s AND startsWith(raw, %s) FORMAT TabSeparated", quote(streamName), quote(`{"id":"kill-`)))
	for line := range strings.SplitSeq(answer, "\n") {
		if fields := strings.Split(line, "\t"); len(fields) == 3 {
			keys[fields[0]] = [2]string{fields[1], fields[2]}
		}
	}
	for _, m := range msgs {
		held, err := r.js.GetMsg(streamName, m.seq)
		if err != nil {
			r.t.Fatal(err)
		}
		want := contractKey(held.Subject, held.Time, string(held.Data))
		if got := keys[m.id]; got[0] != want || got[1] != strconv.FormatInt(held.Time.UnixNano(), 10) {
			r.t.Fatalf("%s is stored with message_key %s and published_at %s; the stream holds it at %d, whose key the contract derives as %s", m.id, got[0], got[1], held.Time.UnixNano(), want)
		}
	}
	row := strings.Split(r.must(0, fmt.Sprintf("SELECT hex(raw), message_key FROM events.bus FINAL WHERE stream = %s AND stream_seq = %d FORMAT TabSeparated", quote(streamName), binary.seq)), "\t")
	held, err := r.js.GetMsg(streamName, binary.seq)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(row) != 2 || row[0] != hex.EncodeToString(binary.data) && row[0] != strings.ToUpper(hex.EncodeToString(binary.data)) || row[1] != contractKey(held.Subject, held.Time, string(held.Data)) {
		r.t.Fatalf("the binary message is stored as %q, want raw %X and the contract's key", row, binary.data)
	}
	if gaps := r.gapsOf(0, r.key()); len(gaps) != 0 {
		r.t.Fatalf("gap rows with no message expired: %s", describeGaps(gaps))
	}
	r.note("after both kills each of the 1,000 messages is read once (events.bus FINAL), with the message_key and published_at the contract derives from the stream's copy, a binary message byte for byte, and no gap row")
	return w
}

// uncapturedExpiry: a caught-up writer writes no gap when only messages it does not capture expire.
func (r *liveRig) uncapturedExpiry() {
	for n := range 20 {
		if _, err := r.js.Publish("notifications.agent.ses_1", fmt.Appendf(nil, "uncaptured-%d", n)); err != nil {
			r.t.Fatal(err)
		}
	}
	through := r.lastSeq()
	r.waitMarkThrough(0, through, time.Minute)
	r.setMaxAge(5 * time.Second)
	r.until("every message expired", time.Minute, func() (bool, string) {
		info := r.streamInfo()
		return info.State.Msgs == 0, fmt.Sprintf("%d messages left", info.State.Msgs)
	})
	r.setMaxAge(0)
	after := r.publish("after-uncaptured", 1, 1)
	r.waitStored(0, after, time.Minute)
	r.waitMarkThrough(0, after[0].seq, time.Minute)
	if gaps := r.gapsOf(0, r.key()); len(gaps) != 0 {
		r.t.Fatalf("gap rows after only messages the writer does not capture expired: %s", describeGaps(gaps))
	}
	r.note("20 uncaptured messages marked through %d and expired with every message before them: no gap row", through)
}

// expiryWhileRefused: with the newest mark at the stream's last sequence, every replica refuses
// the writer's inserts while 100 messages expire under a one-minute max age; once both are back,
// one gap row holds exactly the range between the writer's position and the stream's new first
// sequence, and every stored row stays.
func (r *liveRig) expiryWhileRefused() {
	before := r.lastSeq()
	r.waitMarkThrough(0, before, time.Minute)
	storedRows := fmt.Sprintf("SELECT count(), uniqExact(message_key) FROM events.bus FINAL WHERE stream = %s FORMAT TabSeparated", quote(streamName))
	kept := r.must(0, storedRows)
	r.onRunning("REVOKE INSERT ON events.* FROM " + writerUser)
	gaps, err := gapsBody([]gapRow{{stream: r.key(), first: 1, last: 1, reason: "refusal control"}})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.writerClickhouse(0, 1).insertEach(context.Background(), "gaps", gaps); exceptionCode(err) != codeAccessDenied {
		r.t.Fatalf("control: an insert as the writer's user answered %v, want Code %d", err, codeAccessDenied)
	}
	r.setMaxAge(time.Minute)
	expired := r.publish("expiry", 1, 100)
	time.Sleep(2 * time.Minute)
	r.setMaxAge(0)
	r.onRunning("GRANT INSERT ON events.* TO " + writerUser)
	if info := r.streamInfo(); info.State.FirstSeq != before+101 {
		r.t.Fatalf("the stream's first sequence after the expiry is %d, want %d: the 100 did not all expire", info.State.FirstSeq, before+101)
	}
	want := gapRow{stream: r.key(), first: before + 1, last: before + 100, reason: reasonExpired + endingCountUnknown}
	r.until("the expiry's one gap row", 2*time.Minute, func() (bool, string) {
		gaps := r.gapsOf(0, r.key())
		return len(gaps) == 1 && gaps[0] == want, describeGaps(gaps)
	})
	if got := r.must(0, storedRows); got != kept {
		r.t.Fatalf("stored rows (count, keys) %q after the outage, want %q: a stored row was lost", got, kept)
	}
	if stored := r.storedIDs(0, "expiry"); len(stored) != 0 {
		r.t.Fatalf("messages stored while every insert was refused: %v", stored)
	}
	r.note("100 messages (%d..%d) expired while every replica refused the writer's inserts: one gap row [%d, %d] %q; stored rows %s kept", expired[0].seq, expired[len(expired)-1].seq, want.first, want.last, want.reason, kept)
}

// replicaStopped: with the first replica stopped, 100 messages are stored and read from the second,
// and the first holds them once it is back.
func (r *liveRig) replicaStopped() {
	r.stopReplica(0)
	msgs := r.publish("stopped", 1, 100)
	r.waitStored(1, msgs, time.Minute)
	r.startReplica(0)
	r.waitStored(0, msgs, 2*time.Minute)
	r.note("with the first replica stopped the 100 messages were stored on the second; the first holds them once back")
}
