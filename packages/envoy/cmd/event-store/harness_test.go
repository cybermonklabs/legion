//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// notificationStream creates the notification stream with persistent id id. In memory: a file
// stream deleted and created again at once under its name sometimes fails to create its store
// ("error creating store for stream"), as two recreation tests did in 2 of 180 runs under -race.
func notificationStream(t *testing.T, js nats.JetStreamContext, id string) {
	t.Helper()
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
		t.Fatal(err)
	}
}

func publishAll(t *testing.T, js nats.JetStreamContext, subject string, payloads ...string) {
	t.Helper()
	for _, payload := range payloads {
		if _, err := js.Publish(subject, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
}

// settled reports whether the writer's durable has no message left to deliver or to be
// acknowledged.
func settled(js nats.JetStreamContext) bool {
	info, err := js.ConsumerInfo(streamName, "event-store")
	return err == nil && info.NumPending == 0 && info.NumAckPending == 0
}

// storeThroughLast stores and acknowledges through w each message its durable delivers, until the
// durable has delivered through the stream's last sequence. A pending count alone can read 0 for a
// message just published, before the durable counts it.
func storeThroughLast(t *testing.T, w *writer) {
	t.Helper()
	for {
		info, err := w.js.ConsumerInfo(streamName, "event-store")
		if err != nil {
			t.Fatal(err)
		}
		stream, err := w.js.StreamInfo(streamName)
		if err != nil {
			t.Fatal(err)
		}
		if info.Delivered.Stream >= stream.State.LastSeq && info.NumAckPending == 0 {
			return
		}
		if err := w.insertAndAck(context.Background(), fetchOne(t, w.js)); err != nil {
			t.Fatal(err)
		}
	}
}

// storedReader reads the stream's stored messages as the writer does, through a bus client of its
// own that the test closes when it ends.
func storedReader(t *testing.T, url string) func(context.Context, string, uint64) (bus.StoredMessage, error) {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName("event-store-test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client.NextStoredMessage
}

// stepWriter builds a writer that a test drives one call at a time, over js and the fake
// replicas, in that order, with a stored-message reader of its own.
func stepWriter(t *testing.T, js nats.JetStreamContext, url string, replicas ...*fakeReplica) writer {
	t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		urls[i] = replica.URL()
	}
	return writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: urls, client: &http.Client{Timeout: 30 * time.Second}}}
}

// setUp runs setup and the read-back it starts, which the serve loop otherwise runs between
// fetches.
func setUp(ctx context.Context, w *writer) error {
	if err := w.setup(ctx); err != nil {
		return err
	}
	for w.readBack != nil {
		if err := w.readBackStep(ctx); err != nil {
			return err
		}
	}
	return nil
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

// seedCoverage inserts rows into events.writer_coverage through replica, as a writer process that
// ran before the test's would have left them there.
func seedCoverage(t *testing.T, replica *fakeReplica, rows ...fakeCoverage) {
	t.Helper()
	var body []byte
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		body = append(append(body, line...), '\n')
	}
	resp, err := http.Post(replica.URL()+"/?deduplicate_insert=disable&query="+url.QueryEscape("INSERT INTO events.writer_coverage FORMAT JSONEachRow"), "application/x-ndjson", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(resp.Body)
		t.Fatalf("seed coverage rows on %s: %s %s", replica.name, resp.Status, detail)
	}
}

// The tables a fake replica holds, each replicated through its own queue.
const (
	busTable      = "bus"
	gapsTable     = "gaps"
	coverageTable = "writer_coverage"
)

var fakeTableNames = []string{busTable, gapsTable, coverageTable}

type fakeBusKey struct{ stream, key string }

type fakeBusRow struct {
	Stream      string `json:"stream"`
	Seq         uint64 `json:"stream_seq"`
	Subject     string `json:"subject"`
	PublishedAt string `json:"published_at"`
	Raw         string `json:"raw"`
}

type fakeGap struct {
	Stream string `json:"stream"`
	First  uint64 `json:"first_seq"`
	Last   uint64 `json:"last_seq"`
	Reason string `json:"reason"`
}

// fakeCoverage is a row of events.writer_coverage as the writer inserts it.
type fakeCoverage struct {
	Stream     string `json:"stream"`
	Replica    string `json:"replica"`
	Covered    uint64 `json:"covered_through"`
	LastSeen   uint64 `json:"last_seen"`
	LastSeenAt string `json:"last_seen_published_at"`
	BusBlock   uint64 `json:"bus_block"`
	GapsBlock  uint64 `json:"gaps_block"`
	At         string `json:"at"`
}

// fakePart is one insert's rows in one table, numbered by its block.
type fakePart struct {
	block    uint64
	bus      []fakeBusRow
	gaps     []fakeGap
	coverage []fakeCoverage
}

// contractKey derives message_key as the plan's contract and the test schema do: the hex SHA-256
// of the subject, the stream timestamp in Unix nanoseconds and the raw bytes, joined by newlines.
func contractKey(t testing.TB, row fakeBusRow) string {
	published, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", row.PublishedAt, time.UTC)
	if err != nil {
		t.Errorf("published_at %q: %v", row.PublishedAt, err)
	}
	sum := sha256.Sum256([]byte(row.Subject + "\n" + strconv.FormatInt(published.UnixNano(), 10) + "\n" + row.Raw))
	return hex.EncodeToString(sum[:])
}

// fakeCluster is the fake replicas of one test, which replicate each table separately, as
// ReplicatedMergeTree does: a replica fetches the parts the others hold whenever it answers, unless
// the test stopped its fetches of that table or the replica holding a part is down.
type fakeCluster struct {
	t        testing.TB
	mu       sync.Mutex
	replicas []*fakeReplica
	// blocks is the next block number each table allocates, from 0, one counter for every replica,
	// as Keeper's allocator is.
	blocks map[string]uint64
	// tokens is Keeper's block history of the inserts that ask for deduplication.
	tokens map[string]bool
}

// newFakeCluster starts a test's fake replicas. Their SYNCs that cannot complete wait out the
// writer's receive_timeout, so the test shortens it to the least ClickHouse accepts.
func newFakeCluster(t testing.TB) *fakeCluster {
	held := syncWait
	syncWait = time.Second
	t.Cleanup(func() { syncWait = held })
	return &fakeCluster{t: t, blocks: map[string]uint64{}, tokens: map[string]bool{}}
}

// fakeReplica serves one replica's HTTP interface. Its {replica} macro is its name; every answer
// names its server in X-ClickHouse-Server-Display-Name. The cluster's lock guards its parts.
type fakeReplica struct {
	cluster *fakeCluster
	name    string
	server  *httptest.Server
	display string
	parts   map[string]map[uint64]*fakePart
	stopped map[string]bool
	// cloned lists, per table, the blocks a clone dropped, as the parts the replica is to fetch.
	cloned    map[string]map[uint64]bool
	down      bool
	refuseBus bool
	// refuseCoverage makes the replica refuse writer_coverage inserts.
	refuseCoverage bool
	syncCode       int
	// queueCleared makes system.replication_queue read empty until the replica's fetches start
	// again, as a cloning replica's does once cloneReplicaIfNeeded cleared its queue.
	queueCleared bool
	reads        int
	inserted     int
	busInserts   int
	// beforeBusInsert, when set, runs before the replica applies its nth bus insert, from 1.
	beforeBusInsert func(n int)
}

// replica starts a fake replica named name, holding what the cluster's other replicas hold, and
// stops it when the test ends.
func (c *fakeCluster) replica(name string) *fakeReplica {
	r := &fakeReplica{cluster: c, name: name, display: name + ".fake", parts: map[string]map[uint64]*fakePart{}, stopped: map[string]bool{}, cloned: map[string]map[uint64]bool{}}
	for _, table := range fakeTableNames {
		r.parts[table], r.cloned[table] = map[uint64]*fakePart{}, map[uint64]bool{}
	}
	c.mu.Lock()
	c.replicas = append(c.replicas, r)
	c.mu.Unlock()
	r.server = httptest.NewServer(r)
	c.t.Cleanup(r.server.Close)
	return r
}

func (r *fakeReplica) URL() string { return r.server.URL }

// pull fetches each part another replica holds and r lacks, table by table, unless r's fetches of
// that table are stopped or the holder is down. The caller holds the cluster's lock.
func (r *fakeReplica) pull() {
	for _, table := range fakeTableNames {
		if r.stopped[table] {
			continue
		}
		for _, other := range r.cluster.replicas {
			if other == r || other.down {
				continue
			}
			for block, part := range other.parts[table] {
				if _, ok := r.parts[table][block]; !ok {
					r.parts[table][block] = part
					delete(r.cloned[table], block)
				}
			}
		}
	}
}

// lacking lists the blocks of table that another replica holds, or that a clone dropped, and r
// does not hold. The caller holds the cluster's lock.
func (r *fakeReplica) lacking(table string) []uint64 {
	missing := map[uint64]bool{}
	for _, other := range r.cluster.replicas {
		if other == r {
			continue
		}
		for block := range other.parts[table] {
			if _, ok := r.parts[table][block]; !ok {
				missing[block] = true
			}
		}
	}
	for block := range r.cloned[table] {
		missing[block] = true
	}
	return slices.Sorted(maps.Keys(missing))
}

func (r *fakeReplica) lock() func() {
	r.cluster.mu.Lock()
	return r.cluster.mu.Unlock
}

// view locks the cluster for a read of the replica, which first fetches what it can, as a replica
// that is up does in the background.
func (r *fakeReplica) view() func() {
	unlock := r.lock()
	if !r.down {
		r.pull()
	}
	return unlock
}

// set puts the replica down, so it answers nothing and no replica fetches from it, and makes it
// refuse bus inserts.
func (r *fakeReplica) set(down, refuseBus bool) {
	defer r.lock()()
	r.down, r.refuseBus = down, refuseBus
}

// refuseCoverageInserts makes the replica refuse, or take again, writer_coverage inserts.
func (r *fakeReplica) refuseCoverageInserts(refuse bool) {
	defer r.lock()()
	r.refuseCoverage = refuse
}

// stop fetches what the replica can fetch now and then stops its fetches of tables, every table
// when none is named, as SYSTEM STOP FETCHES does.
func (r *fakeReplica) stop(tables ...string) {
	defer r.lock()()
	r.pull()
	if len(tables) == 0 {
		tables = fakeTableNames
	}
	for _, table := range tables {
		r.stopped[table] = true
	}
}

// start lets the replica fetch tables again, every table when none is named.
func (r *fakeReplica) start(tables ...string) {
	defer r.lock()()
	if len(tables) == 0 {
		tables = fakeTableNames
	}
	for _, table := range tables {
		delete(r.stopped, table)
	}
	r.queueCleared = false
}

// clearQueue empties what the replica's system.replication_queue answers until start.
func (r *fakeReplica) clearQueue() {
	defer r.lock()()
	r.queueCleared = true
}

// clone drops the replica's parts of table from block from up to, not including, block to (a
// coverage row's bound), and lists them as parts it is to fetch, as a clone of a lost replica
// detaches the parts the source does not hold under the same name. The parts below from stay.
func (r *fakeReplica) clone(table string, from, to uint64) {
	defer r.lock()()
	for block := range r.parts[table] {
		if block >= from && block < to {
			delete(r.parts[table], block)
			r.cloned[table][block] = true
		}
	}
}

// refuseSync makes the replica answer each SYNC with exception code, 0 for none.
func (r *fakeReplica) refuseSync(code int) {
	defer r.lock()()
	r.syncCode = code
}

// answerAs makes the replica's answers name another server, as an address that now reaches
// another replica does.
func (r *fakeReplica) answerAs(display string) {
	defer r.lock()()
	r.display = display
}

func (r *fakeReplica) onBusInsert(hook func(n int)) {
	defer r.lock()()
	r.beforeBusInsert = hook
}

func (r *fakeReplica) coverageReads() int {
	defer r.lock()()
	return r.reads
}

// insertedRows counts every bus row inserted through the replica, before a FINAL read collapses
// them.
func (r *fakeReplica) insertedRows() int {
	defer r.lock()()
	return r.inserted
}

// busRows is the replica's bus rows as a FINAL read sees them. The caller holds the cluster's lock.
func (r *fakeReplica) busRows() map[fakeBusKey]fakeBusRow {
	rows := map[fakeBusKey]fakeBusRow{}
	for _, part := range r.parts[busTable] {
		for _, row := range part.bus {
			rows[fakeBusKey{row.Stream, contractKey(r.cluster.t, row)}] = row
		}
	}
	return rows
}

// raws counts the stored rows of each payload the replica holds, as a FINAL read sees them.
func (r *fakeReplica) raws() map[string]int {
	defer r.view()()
	counts := map[string]int{}
	for _, row := range r.busRows() {
		counts[row.Raw]++
	}
	return counts
}

func (r *fakeReplica) subjects() []string {
	defer r.view()()
	var subjects []string
	for _, row := range r.busRows() {
		subjects = append(subjects, row.Subject)
	}
	slices.Sort(subjects)
	return subjects
}

func (r *fakeReplica) gapList() []fakeGap {
	defer r.view()()
	set := map[fakeGap]bool{}
	for _, part := range r.parts[gapsTable] {
		for _, gap := range part.gaps {
			set[gap] = true
		}
	}
	gaps := slices.Collect(maps.Keys(set))
	slices.SortFunc(gaps, func(a, b fakeGap) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return gaps
}

// coverageRows is the replica's coverage rows as a FINAL read sees them: the newest by at of each
// (stream, replica). The caller holds the cluster's lock.
func (r *fakeReplica) coverageRows() []fakeCoverage {
	newest := map[[2]string]fakeCoverage{}
	for _, block := range slices.Sorted(maps.Keys(r.parts[coverageTable])) {
		for _, row := range r.parts[coverageTable][block].coverage {
			key := [2]string{row.Stream, row.Replica}
			if kept, ok := newest[key]; !ok || row.At >= kept.At {
				newest[key] = row
			}
		}
	}
	rows := slices.Collect(maps.Values(newest))
	slices.SortFunc(rows, func(a, b fakeCoverage) int {
		return strings.Compare(a.Stream+"\x00"+a.Replica, b.Stream+"\x00"+b.Replica)
	})
	return rows
}

// coverage is the newest row the replica holds under key, of any stream, or none.
func (r *fakeReplica) coverage(key string) fakeCoverage {
	defer r.view()()
	var newest fakeCoverage
	for _, row := range r.coverageRows() {
		if row.Replica == key && row.At >= newest.At {
			newest = row
		}
	}
	return newest
}

// own is the newest row the replica holds of itself, of any stream, or none.
func (r *fakeReplica) own() fakeCoverage { return r.coverage(r.name) }

// allCoverage is every coverage row the replica holds, as a FINAL read sees them.
func (r *fakeReplica) allCoverage() []fakeCoverage {
	defer r.view()()
	return r.coverageRows()
}

// fakeBackup is a replica's tables as a backup holds them.
type fakeBackup map[string]map[uint64]*fakePart

func (r *fakeReplica) backup() fakeBackup {
	defer r.lock()()
	r.pull()
	saved := fakeBackup{}
	for _, table := range fakeTableNames {
		saved[table] = maps.Clone(r.parts[table])
	}
	return saved
}

// restore sets every replica's tables back to backup, as DROP … SYNC and RESTORE do: Keeper's
// block history goes with the dropped tables.
func (c *fakeCluster) restore(backup fakeBackup) {
	c.restoreParts(backup, false)
}

// restoreKeepingBlockHistory sets every replica's tables back to backup while Keeper keeps the
// token of every insert since, as a restore into tables whose replication path survives does.
func (c *fakeCluster) restoreKeepingBlockHistory(backup fakeBackup) {
	c.restoreParts(backup, true)
}

func (c *fakeCluster) restoreParts(backup fakeBackup, keepHistory bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.replicas {
		for _, table := range fakeTableNames {
			r.parts[table] = maps.Clone(backup[table])
			r.cloned[table] = map[uint64]bool{}
		}
	}
	if !keepHistory {
		c.tokens = map[string]bool{}
	}
}

// duplicate reports whether Keeper's block history drops this insert, and records it otherwise.
// ClickHouse 26.8 deduplicates every insert into a replicated table unless deduplicate_insert is
// disable, which supersedes insert_deduplicate; it knows an insert by its token, or by its bytes
// when it has none. The caller holds the cluster's lock.
func (c *fakeCluster) duplicate(req *http.Request, query string, body []byte) bool {
	if req.URL.Query().Get("deduplicate_insert") == "disable" {
		return false
	}
	block := req.URL.Query().Get("insert_deduplication_token")
	if block == "" {
		sum := sha256.Sum256(append([]byte(query+"\n"), body...))
		block = "content:" + hex.EncodeToString(sum[:])
	}
	if c.tokens[block] {
		return true
	}
	c.tokens[block] = true
	return false
}

var (
	ownRowFilter = regexp.MustCompile(`stream = '((?:[^'\\]|\\.)*)' AND replica = '((?:[^'\\]|\\.)*)'`)
	syncQuery    = regexp.MustCompile(`^SYSTEM SYNC REPLICA events\.(\w+) LIGHTWEIGHT$`)
)

// exception answers as ClickHouse refuses a request: with its exception code in a header and in
// the body.
func exception(w http.ResponseWriter, code int, name, message string) {
	w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(code))
	http.Error(w, fmt.Sprintf("Code: %d. DB::Exception: %s. (%s)", code, message, name), http.StatusInternalServerError)
}

func (r *fakeReplica) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	unlock := r.lock()
	if r.down {
		unlock()
		http.Error(w, "replica down", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set(displayHeader, r.display)
	r.pull()
	query := req.URL.Query().Get("query")
	statement := strings.TrimSpace(string(body))
	if match := syncQuery.FindStringSubmatch(statement); query == "" && match != nil {
		unlock()
		r.sync(w, req, match[1])
		return
	}
	defer unlock()
	switch {
	case query == "" && statement == "SELECT getMacro('replica')":
		fmt.Fprintln(w, r.name)
	case query == "" && strings.Contains(statement, "FROM system.parts"):
		for _, table := range []string{busTable, gapsTable} {
			if len(r.parts[table]) > 0 {
				fmt.Fprintf(w, "{\"table\":%q,\"bound\":\"%d\"}\n", table, slices.Max(slices.Collect(maps.Keys(r.parts[table])))+1)
			}
		}
	case query == "" && strings.Contains(statement, "FROM system.replication_queue"):
		for _, table := range []string{busTable, gapsTable} {
			if r.queueCleared {
				break
			}
			for _, block := range r.lacking(table) {
				fmt.Fprintf(w, "{\"table\":%q,\"new_part_name\":\"all_%d_%d_0\"}\n", table, block, block)
			}
		}
	case query == "" && strings.Contains(statement, "FROM events.writer_coverage"):
		r.reads++
		r.answerCoverage(w, statement)
	case strings.HasPrefix(query, "INSERT INTO events."):
		r.insert(w, req, query, body, unlock)
	default:
		r.cluster.t.Errorf("unexpected request: query %q, body %q", query, body)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}
}

// sync answers SYSTEM SYNC REPLICA: success once the replica holds every part of the table another
// replica holds; otherwise, after the request's receive_timeout, Code 159.
func (r *fakeReplica) sync(w http.ResponseWriter, req *http.Request, table string) {
	unlock := r.lock()
	code := r.syncCode
	lacking := len(r.lacking(table)) > 0
	unlock()
	if code != 0 {
		exception(w, code, "TABLE_IS_READ_ONLY", "Table is in readonly mode")
		return
	}
	if !lacking {
		return
	}
	wait, err := strconv.ParseFloat(req.URL.Query().Get("receive_timeout"), 64)
	if err != nil {
		wait = 300
	}
	select {
	case <-req.Context().Done():
		return
	case <-time.After(time.Duration(wait * float64(time.Second))):
	}
	unlock = r.lock()
	r.pull()
	lacking = len(r.lacking(table)) > 0
	unlock()
	if lacking {
		exception(w, 159, "TIMEOUT_EXCEEDED", "SYNC REPLICA events."+table+": command timed out. See the 'receive_timeout' setting")
	}
}

// answerCoverage answers a read of events.writer_coverage FINAL, every row or the one row a
// stream and replica filter names. The caller holds the cluster's lock.
func (r *fakeReplica) answerCoverage(w http.ResponseWriter, statement string) {
	stream, replica, filtered := "", "", false
	if match := ownRowFilter.FindStringSubmatch(statement); match != nil {
		stream, replica, filtered = unquote(match[1]), unquote(match[2]), true
	}
	for _, row := range r.coverageRows() {
		if filtered && (row.Stream != stream || row.Replica != replica) {
			continue
		}
		lastSeen, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", row.LastSeenAt, time.UTC)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		at, err := time.ParseInLocation("2006-01-02 15:04:05.999", row.At, time.UTC)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "{\"stream\":%q,\"replica\":%q,\"covered_through\":\"%d\",\"last_seen\":\"%d\",\"last_seen_ns\":\"%d\",\"bus_block\":\"%d\",\"gaps_block\":\"%d\",\"at_ms\":\"%d\"}\n",
			row.Stream, row.Replica, row.Covered, row.LastSeen, lastSeen.UnixNano(), row.BusBlock, row.GapsBlock, at.UnixMilli())
	}
}

func unquote(literal string) string {
	return strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(literal)
}

// insert applies an insert as a part of its own, numbered by the table's next block. The caller
// holds the cluster's lock, which insert releases around the bus insert hook.
func (r *fakeReplica) insert(w http.ResponseWriter, req *http.Request, query string, body []byte, unlock func()) {
	table := strings.TrimSuffix(strings.TrimPrefix(query, "INSERT INTO events."), " FORMAT JSONEachRow")
	if !slices.Contains(fakeTableNames, table) {
		r.cluster.t.Errorf("insert into an unknown table: %q", query)
		http.Error(w, "unknown table", http.StatusBadRequest)
		return
	}
	if table == coverageTable && r.refuseCoverage {
		http.Error(w, "insert refused", http.StatusServiceUnavailable)
		return
	}
	if table == busTable {
		if r.refuseBus {
			http.Error(w, "insert refused", http.StatusServiceUnavailable)
			return
		}
		r.busInserts++
		if hook := r.beforeBusInsert; hook != nil {
			n := r.busInserts
			unlock()
			hook(n)
			r.cluster.mu.Lock()
		}
	}
	if r.cluster.duplicate(req, query, body) {
		return
	}
	part := &fakePart{}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var err error
		switch table {
		case busTable:
			var row fakeBusRow
			err = json.Unmarshal(scanner.Bytes(), &row)
			part.bus = append(part.bus, row)
		case gapsTable:
			var gap fakeGap
			err = json.Unmarshal(scanner.Bytes(), &gap)
			part.gaps = append(part.gaps, gap)
		case coverageTable:
			var row fakeCoverage
			err = json.Unmarshal(scanner.Bytes(), &row)
			part.coverage = append(part.coverage, row)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	part.block = r.cluster.blocks[table]
	r.cluster.blocks[table]++
	r.parts[table][part.block] = part
	r.inserted += len(part.bus)
}

// startWriter runs the writer's command against natsURL and the replicas, in that order, and
// returns a stop that waits for it to end.
func startWriter(t *testing.T, natsURL string, replicas ...*fakeReplica) (stop func()) {
	t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		urls[i] = replica.URL()
	}
	t.Setenv("NATS_URLS", natsURL)
	t.Setenv("CLICKHOUSE_URLS", strings.Join(urls, ","))
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-finished; err != nil {
				t.Errorf("writer: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitUntil(t *testing.T, what string, within time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
