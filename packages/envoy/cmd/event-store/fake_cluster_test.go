//go:build unix

package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeInsert is one insert request a fake replica answered.
type fakeInsert struct {
	Replica string
	Table   string
	// Settings is every URL parameter the request carried but query.
	Settings url.Values
	Quorum   int
	Rows     int
	// Code is the exception code the fake answered, 0 for success, fakeHungUp when the replica
	// went down before it answered.
	Code int
	// Stored says the insert left a part on the replica that took it.
	Stored bool
	// Deduplicated says Keeper's block history dropped the insert.
	Deduplicated bool
}

const fakeHungUp = -1

// fakeBackup is a replica's tables as one backup of each holds them.
type fakeBackup map[string][]*fakePart

// fakeCluster is the fake replicas of one test and the Keeper they share.
type fakeCluster struct {
	t        testing.TB
	mu       sync.Mutex
	replicas []*fakeReplica
	// next is the next block number of each table, from 0, one counter for every replica, as
	// Keeper's allocator is.
	next map[string]uint64
	// history is Keeper's block history of each table: the ids of the inserts it deduplicates.
	history     map[string]map[string]bool
	keeperIsOut bool
	profile     map[string]string
	quorumWait  time.Duration
	marksTTL    time.Duration
	log         []fakeInsert
	// dirty says a replica may have a part to fetch.
	dirty bool
	// changed is closed and replaced on every change, which a quorum's wait watches.
	changed chan struct{}
	done    chan struct{}
	closing sync.Once
}

func newFakeCluster(t testing.TB) *fakeCluster {
	c := &fakeCluster{t: t, next: map[string]uint64{}, history: map[string]map[string]bool{}, profile: map[string]string{}, changed: make(chan struct{}), done: make(chan struct{})}
	for _, table := range fakeTableNames {
		c.history[table] = map[string]bool{}
	}
	return c
}

// fakeReplica is one replica of the cluster. Its {replica} macro is its name; every answer names
// its server in X-ClickHouse-Server-Display-Name. The cluster's lock guards it.
type fakeReplica struct {
	cluster *fakeCluster
	name    string
	display string
	// server is the replica's address; an unlisted replica has none.
	server *httptest.Server
	parts  map[string]map[uint64]*fakePart
	// blocks is every block the replica's parts of each table cover.
	blocks         map[string]map[uint64]bool
	stopped        map[string]bool
	refused        map[string]bool
	failing        map[string]map[uint64]bool
	isDown         bool
	sessionExpired bool
	readRefused    bool
	answered       map[string]int
}

func (c *fakeCluster) lock() func() {
	c.mu.Lock()
	return c.mu.Unlock
}

// replica adds a replica with an address, which the test stops when it ends.
func (c *fakeCluster) replica(name string) *fakeReplica {
	r := c.add(name)
	r.server = httptest.NewServer(r)
	c.t.Cleanup(func() {
		c.closing.Do(func() { close(c.done) })
		r.server.Close()
	})
	return r
}

// unlistedReplica adds a replica that has no address: it counts in system.replicas and in every
// quorum, and fetches as any replica does, but no request reaches it.
func (c *fakeCluster) unlistedReplica(name string) *fakeReplica {
	return c.add(name)
}

func (c *fakeCluster) add(name string) *fakeReplica {
	r := &fakeReplica{cluster: c, name: name, display: name + ".fake", parts: map[string]map[uint64]*fakePart{}, blocks: map[string]map[uint64]bool{}, stopped: map[string]bool{}, refused: map[string]bool{}, failing: map[string]map[uint64]bool{}, answered: map[string]int{}}
	for _, table := range fakeTableNames {
		r.parts[table], r.blocks[table], r.failing[table] = map[uint64]*fakePart{}, map[uint64]bool{}, map[uint64]bool{}
	}
	defer c.lock()()
	c.replicas = append(c.replicas, r)
	c.touch()
	return r
}

// URL is the replica's address, or "" for an unlisted replica.
func (r *fakeReplica) URL() string {
	if r.server == nil {
		return ""
	}
	return r.server.URL
}

// touch records a change: a replica may have a part to fetch, and a quorum's wait looks again.
// The caller holds the cluster's lock.
func (c *fakeCluster) touch() {
	c.dirty = true
	close(c.changed)
	c.changed = make(chan struct{})
}

// live says the replica holds a Keeper session: it is up, its session has not expired, and Keeper
// answers. The caller holds the cluster's lock.
func (r *fakeReplica) live() bool {
	return !r.isDown && !r.sessionExpired && !r.cluster.keeperIsOut
}

// settle lets every live replica fetch each part a replica that is up holds and it lacks, table by
// table, unless its fetches of that table are stopped or a failpoint holds that part. The caller
// holds the cluster's lock.
func (c *fakeCluster) settle() {
	moved := false
	for c.dirty {
		c.dirty = false
		for _, x := range c.replicas {
			if !x.live() {
				continue
			}
			for _, table := range fakeTableNames {
				if x.stopped[table] {
					continue
				}
				for _, y := range c.replicas {
					if y == x || y.isDown {
						continue
					}
					for _, id := range slices.Sorted(maps.Keys(y.parts[table])) {
						if part := y.parts[table][id]; x.lacks(table, part) && !x.failsFetchOf(table, part) {
							x.take(table, part)
							c.dirty, moved = true, true
						}
					}
				}
			}
		}
	}
	if moved {
		close(c.changed)
		c.changed = make(chan struct{})
	}
}

func (r *fakeReplica) lacks(table string, part *fakePart) bool {
	return slices.ContainsFunc(part.covered, func(block uint64) bool { return !r.blocks[table][block] })
}

func (r *fakeReplica) failsFetchOf(table string, part *fakePart) bool {
	return slices.ContainsFunc(part.covered, func(block uint64) bool { return r.failing[table][block] })
}

// take adds part to the replica, in place of the parts it covers.
func (r *fakeReplica) take(table string, part *fakePart) {
	if len(part.covered) > 1 {
		for id, held := range r.parts[table] {
			if !slices.ContainsFunc(held.covered, func(block uint64) bool { return !slices.Contains(part.covered, block) }) {
				delete(r.parts[table], id)
			}
		}
	}
	r.parts[table][part.id] = part
	for _, block := range part.covered {
		r.blocks[table][block] = true
	}
}

// write stores rows as a new part of table on the replica. The caller holds the cluster's lock.
func (r *fakeReplica) write(table string, rows []fakeRow) *fakePart {
	c := r.cluster
	block := c.next[table]
	c.next[table]++
	part := &fakePart{id: block, covered: []uint64{block}, rows: rows}
	r.take(table, part)
	c.touch()
	return part
}

// holders counts the replicas that hold every block of part.
func (c *fakeCluster) holders(table string, part *fakePart) int {
	n := 0
	for _, x := range c.replicas {
		if !x.lacks(table, part) {
			n++
		}
	}
	return n
}

func (c *fakeCluster) liveReplicas() int {
	n := 0
	for _, x := range c.replicas {
		if x.live() {
			n++
		}
	}
	return n
}

// control applies a change of the test's under the cluster's lock, after every replica fetched
// what it could until then.
func (c *fakeCluster) control(change func()) {
	defer c.lock()()
	c.settle()
	change()
	c.touch()
}

func (c *fakeCluster) tablesOrAll(tables []string) []string {
	if len(tables) == 0 {
		return fakeTableNames
	}
	for _, table := range tables {
		if !slices.Contains(fakeTableNames, table) {
			c.t.Fatalf("the fakes hold no table %q", table)
		}
	}
	return tables
}

// down makes the replica answer nothing, as a stopped pod: each request's connection closes with
// no answer, and no replica fetches from it.
func (r *fakeReplica) down() { r.cluster.control(func() { r.isDown = true }) }

func (r *fakeReplica) up() { r.cluster.control(func() { r.isDown = false }) }

// stopFetches stops the replica's fetches of tables, every table when none is named, as SYSTEM
// STOP FETCHES does. The replica still takes inserts.
func (r *fakeReplica) stopFetches(tables ...string) {
	r.cluster.control(func() {
		for _, table := range r.cluster.tablesOrAll(tables) {
			r.stopped[table] = true
		}
	})
}

func (r *fakeReplica) startFetches(tables ...string) {
	r.cluster.control(func() {
		for _, table := range r.cluster.tablesOrAll(tables) {
			delete(r.stopped, table)
		}
	})
}

// refuseInserts makes the replica refuse inserts into tables, every table when none is named, with
// Code 252, plain and quorum alike. A bus insert is refused too while the replica refuses
// bus_items, as events.bus_items_mv's insert fails with it.
func (r *fakeReplica) refuseInserts(tables ...string) {
	r.cluster.control(func() {
		for _, table := range r.cluster.tablesOrAll(tables) {
			r.refused[table] = true
		}
	})
}

func (r *fakeReplica) takeInserts(tables ...string) {
	r.cluster.control(func() {
		for _, table := range r.cluster.tablesOrAll(tables) {
			delete(r.refused, table)
		}
	})
}

// blockFetch makes the replica fail its fetch of the parts that cover blocks of table, as the
// failpoint replicated_queue_fail_next_entry on those parts does; it fetches every other part.
func (r *fakeReplica) blockFetch(table string, blocks ...uint64) {
	failing := r.failing[r.cluster.tablesOrAll([]string{table})[0]]
	r.cluster.control(func() {
		for _, block := range blocks {
			failing[block] = true
		}
	})
}

func (r *fakeReplica) unblockFetch(table string, blocks ...uint64) {
	failing := r.failing[r.cluster.tablesOrAll([]string{table})[0]]
	r.cluster.control(func() {
		for _, block := range blocks {
			delete(failing, block)
		}
	})
}

// expireSession ends the replica's Keeper session while it stays up: it reads system.replicas
// with is_session_expired 1, refuses every insert with Code 242, fetches nothing, and the other
// replicas read it as inactive.
func (r *fakeReplica) expireSession() { r.cluster.control(func() { r.sessionExpired = true }) }

func (r *fakeReplica) renewSession() { r.cluster.control(func() { r.sessionExpired = false }) }

// refuseReplicaRead makes the replica refuse the system.replicas read with Code 497, as a removed
// grant does, while it answers every other request.
func (r *fakeReplica) refuseReplicaRead() { r.cluster.control(func() { r.readRefused = true }) }

func (r *fakeReplica) allowReplicaRead() { r.cluster.control(func() { r.readRefused = false }) }

// answerAs makes the replica's answers name another server, as an address that now reaches
// another replica does.
func (r *fakeReplica) answerAs(display string) { r.cluster.control(func() { r.display = display }) }

// keeperDown takes Keeper's quorum away: every replica's session expires, so every replicated
// insert fails with Code 242, with quorum and without it, every system.replicas read shows
// is_session_expired 1, and no replica fetches.
func (c *fakeCluster) keeperDown() { c.control(func() { c.keeperIsOut = true }) }

func (c *fakeCluster) keeperUp() { c.control(func() { c.keeperIsOut = false }) }

// setProfile sets a setting in the server profile of every replica: the value an insert that does
// not send the setting runs with.
func (c *fakeCluster) setProfile(setting, value string) {
	c.control(func() { c.profile[setting] = value })
}

// setQuorumTimeout makes every quorum insert wait d before Code 319, whatever its
// insert_quorum_timeout says; 0 goes back to the request's.
func (c *fakeCluster) setQuorumTimeout(d time.Duration) { c.control(func() { c.quorumWait = d }) }

// setMarksTTL replaces the marks TTL's interval, which OPTIMIZE … FINAL applies.
func (c *fakeCluster) setMarksTTL(d time.Duration) { c.control(func() { c.marksTTL = d }) }

// setting is the value an insert runs with: the request's, else the profile's, else 26.8's
// default.
func (c *fakeCluster) setting(params url.Values, name string) string {
	if params.Has(name) {
		return params.Get(name)
	}
	if value, ok := c.profile[name]; ok {
		return value
	}
	return fakeDefaults[name]
}

func (c *fakeCluster) ttl(table string) time.Duration {
	if table == fakeMarks && c.marksTTL > 0 {
		return c.marksTTL
	}
	return fakeSchema[table].ttl
}

// restore sets every replica's tables, every table when none is named, back to saved, as DROP …
// SYNC and RESTORE on each replica do: Keeper's block history of those tables goes with them.
func (c *fakeCluster) restore(saved fakeBackup, tables ...string) {
	c.restoreTables(saved, fakeDropHistory, tables)
}

// restoreKeepingBlockHistory sets every replica's tables back to saved while Keeper keeps the
// block history of every insert since, as a rollback into tables whose replication path survives
// does.
func (c *fakeCluster) restoreKeepingBlockHistory(saved fakeBackup, tables ...string) {
	c.restoreTables(saved, fakeKeepHistory, tables)
}

type fakeHistory int

const (
	fakeDropHistory fakeHistory = iota
	fakeKeepHistory
)

func (c *fakeCluster) restoreTables(saved fakeBackup, history fakeHistory, tables []string) {
	c.control(func() {
		for _, table := range c.tablesOrAll(tables) {
			for _, x := range c.replicas {
				x.parts[table], x.blocks[table] = map[uint64]*fakePart{}, map[uint64]bool{}
				for _, part := range saved[table] {
					x.take(table, part)
				}
			}
			if history == fakeDropHistory {
				c.history[table] = map[string]bool{}
			}
		}
	})
}

// backup is the replica's tables as a backup taken on it now holds them.
func (r *fakeReplica) backup() fakeBackup {
	defer r.cluster.lock()()
	r.cluster.settle()
	saved := fakeBackup{}
	for _, table := range fakeTableNames {
		saved[table] = r.orderedParts(table)
	}
	return saved
}

// inserts is every insert request the replicas answered into table, every table for "", in the
// order they arrived.
func (c *fakeCluster) inserts(table string) []fakeInsert {
	defer c.lock()()
	var inserts []fakeInsert
	for _, insert := range c.log {
		if table == "" || insert.Table == table {
			inserts = append(inserts, insert)
		}
	}
	return inserts
}

// busBlocks is the block of each bus part, on any replica, that holds a row with raw bytes raw.
func (c *fakeCluster) busBlocks(raw string) []uint64 {
	defer c.lock()()
	blocks := map[uint64]bool{}
	for _, x := range c.replicas {
		for _, part := range x.parts[fakeBus] {
			if slices.ContainsFunc(part.rows, func(row fakeRow) bool { return row.textOf("raw") == raw }) {
				for _, block := range part.covered {
					blocks[block] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(blocks))
}

// requests counts the requests of kind the replica answered.
func (r *fakeReplica) requests(kind string) int {
	defer r.cluster.lock()()
	return r.answered[kind]
}

// seed stores rows in table on the replica as one plain insert would, past every control and out
// of the insert log, as a writer that ran before the test's would have left them. A bus seed
// writes its bus_items rows too.
func (r *fakeReplica) seed(table string, rows ...fakeRow) {
	c := r.cluster
	tb := fakeSchema[c.tablesOrAll([]string{table})[0]]
	parsed, err := tb.parseRows([]byte(fakeBody(table, rows...)))
	if err != nil {
		c.t.Fatalf("seed events.%s on %s: %v", table, r.name, err)
	}
	defer c.lock()()
	c.settle()
	r.write(table, parsed)
	if table == fakeBus {
		r.write(fakeItems, fakeItemsOf(parsed))
	}
}

// optimizeFinal sends OPTIMIZE TABLE events.<table> FINAL to the replica, as the test would to a
// live one.
func (r *fakeReplica) optimizeFinal(table string) {
	c := r.cluster
	if r.server == nil {
		c.t.Fatalf("replica %s has no address to send OPTIMIZE to", r.name)
	}
	resp, err := http.Post(r.URL(), "text/plain", strings.NewReader("OPTIMIZE TABLE events."+table+" FINAL"))
	if err != nil {
		c.t.Fatalf("OPTIMIZE TABLE events.%s FINAL on %s: %v", table, r.name, err)
	}
	defer resp.Body.Close()
	if detail, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
		c.t.Fatalf("OPTIMIZE TABLE events.%s FINAL on %s: %s %s", table, r.name, resp.Status, detail)
	}
}

// orderedParts is the replica's parts of table, oldest first. The caller holds the cluster's lock.
func (r *fakeReplica) orderedParts(table string) []*fakePart {
	parts := slices.Collect(maps.Values(r.parts[table]))
	slices.SortFunc(parts, func(a, b *fakePart) int { return cmp.Compare(a.last(), b.last()) })
	return parts
}

// final is the replica's rows of table as a FINAL read on it sees them.
func (r *fakeReplica) final(table string) []fakeRow {
	defer r.cluster.lock()()
	r.cluster.settle()
	return fakeSchema[table].final(r.orderedParts(table))
}

type fakeBusRow struct {
	Stream      string
	Seq         uint64
	Subject     string
	PublishedAt time.Time
	WrittenAt   time.Time
	Raw         string
	MessageKey  string
}

func (b fakeBusRow) row() fakeRow {
	return fakeRow{"stream": b.Stream, "stream_seq": b.Seq, "subject": b.Subject, "published_at": b.PublishedAt, "written_at": b.WrittenAt, "raw": b.Raw}
}

type fakeGap struct {
	Stream  string
	First   uint64
	Last    uint64
	FoundAt time.Time
	Reason  string
}

func (g fakeGap) row() fakeRow {
	return fakeRow{"stream": g.Stream, "first_seq": g.First, "last_seq": g.Last, "found_at": g.FoundAt, "reason": g.Reason}
}

// key is the gap's canary, as a mark names it: <stream>@<id>|first_seq/last_seq/reason.
func (g fakeGap) key() string {
	return fmt.Sprintf("%s|%d/%d/%s", g.Stream, g.First, g.Last, g.Reason)
}

type fakeMark struct {
	Stream       string
	Filters      string
	Through      uint64
	ThroughKey   string
	Created      time.Time
	Seen         uint64
	SeenKey      string
	Canaries     []string
	PrevCanaries []string
	Writer       string
	At           time.Time
}

func (m fakeMark) row() fakeRow {
	return fakeRow{"stream": m.Stream, "filters": m.Filters, "through": m.Through, "through_key": m.ThroughKey, "created": m.Created, "seen": m.Seen, "seen_key": m.SeenKey, "canaries": m.Canaries, "prev_canaries": m.PrevCanaries, "writer": m.Writer, "at": m.At}
}

type fakeItem struct {
	Project     string
	IssueKey    string
	Kind        string
	PublishedAt time.Time
	Stream      string
	MessageKey  string
	Seq         uint64
	Index       uint64
	Item        string
}

// busFinal is the replica's events.bus FINAL.
func (r *fakeReplica) busFinal() []fakeBusRow {
	var rows []fakeBusRow
	for _, row := range r.final(fakeBus) {
		rows = append(rows, fakeBusRow{Stream: row.textOf("stream"), Seq: row.uintOf("stream_seq"), Subject: row.textOf("subject"), PublishedAt: row.timeOf("published_at"), WrittenAt: row.timeOf("written_at"), Raw: row.textOf("raw"), MessageKey: row.textOf("message_key")})
	}
	return rows
}

// gapsFinal is the replica's events.gaps FINAL.
func (r *fakeReplica) gapsFinal() []fakeGap {
	var gaps []fakeGap
	for _, row := range r.final(fakeGaps) {
		gaps = append(gaps, fakeGap{Stream: row.textOf("stream"), First: row.uintOf("first_seq"), Last: row.uintOf("last_seq"), FoundAt: row.timeOf("found_at"), Reason: row.textOf("reason")})
	}
	return gaps
}

// marksFinal is the replica's events.writer_marks FINAL.
func (r *fakeReplica) marksFinal() []fakeMark {
	var marks []fakeMark
	for _, row := range r.final(fakeMarks) {
		marks = append(marks, fakeMark{Stream: row.textOf("stream"), Filters: row.textOf("filters"), Through: row.uintOf("through"), ThroughKey: row.textOf("through_key"), Created: row.timeOf("created"), Seen: row.uintOf("seen"), SeenKey: row.textOf("seen_key"), Canaries: row.textsOf("canaries"), PrevCanaries: row.textsOf("prev_canaries"), Writer: row.textOf("writer"), At: row.timeOf("at")})
	}
	return marks
}

// itemsFinal is the replica's events.bus_items FINAL.
func (r *fakeReplica) itemsFinal() []fakeItem {
	var items []fakeItem
	for _, row := range r.final(fakeItems) {
		items = append(items, fakeItem{Project: row.textOf("project"), IssueKey: row.textOf("issue_key"), Kind: row.textOf("kind"), PublishedAt: row.timeOf("published_at"), Stream: row.textOf("stream"), MessageKey: row.textOf("message_key"), Seq: row.uintOf("stream_seq"), Index: row.uintOf("item_index"), Item: row.textOf("item")})
	}
	return items
}

// raws counts the replica's events.bus FINAL rows of each payload.
func (r *fakeReplica) raws() map[string]int {
	counts := map[string]int{}
	for _, row := range r.busFinal() {
		counts[row.Raw]++
	}
	return counts
}
