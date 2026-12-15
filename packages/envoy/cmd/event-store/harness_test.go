//go:build unix

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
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
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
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

// The fake replicas: one ClickHouse cluster of the events tables, answering over HTTP exactly the
// statements of the writer's contract and flagging any other request as a defect. Each table
// replicates on its own, as ReplicatedMergeTree does: a replica that is up and holds a Keeper
// session fetches every part another replica that is up holds, unless the test stopped its
// fetches of that table or set a failpoint on that part. Fetching is modelled as immediate:
// every request, view and control first lets each replica fetch what it can.

// The tables of the events cluster, in the order system.replicas answers them.
const (
	fakeBus   = "bus"
	fakeGaps  = "gaps"
	fakeMarks = "writer_marks"
	fakeItems = "bus_items"
)

var fakeTableNames = []string{fakeBus, fakeGaps, fakeMarks, fakeItems}

// fakeMarksDDL is events.writer_marks in the shape of the plan's rule 3. The fakes take the marks'
// columns, sorting key and TTL from this one statement, so the schema the deployment repository
// settles is one edit here, as it is one edit in testdata/schema.sql for the live stack.
const fakeMarksDDL = `CREATE TABLE IF NOT EXISTS events.writer_marks (stream LowCardinality(String), filters String, through UInt64, through_key String, created DateTime64(9, 'UTC'), seen UInt64, seen_key String, canaries Array(String), prev_canaries Array(String), writer String, at DateTime64(3, 'UTC')) ENGINE = ReplicatedReplacingMergeTree ORDER BY (stream, through, through_key, writer, at) TTL toDateTime(at) + INTERVAL 30 DAY`

const (
	fakeBusDDL   = `CREATE TABLE IF NOT EXISTS events.bus (stream LowCardinality(String), stream_seq UInt64, subject String, published_at DateTime64(9, 'UTC'), written_at DateTime64(3, 'UTC'), raw String, message_key String MATERIALIZED lower(hex(SHA256(concat(subject, '\n', toString(toUnixTimestamp64Nano(published_at)), '\n', raw))))) ENGINE = ReplicatedReplacingMergeTree ORDER BY (stream, message_key)`
	fakeGapsDDL  = `CREATE TABLE IF NOT EXISTS events.gaps (stream LowCardinality(String), first_seq UInt64, last_seq UInt64, found_at DateTime64(3, 'UTC'), reason String) ENGINE = ReplicatedReplacingMergeTree ORDER BY (stream, first_seq, last_seq, reason)`
	fakeItemsDDL = `CREATE TABLE IF NOT EXISTS events.bus_items (project LowCardinality(String), issue_key String, kind LowCardinality(String), published_at DateTime64(9, 'UTC'), stream LowCardinality(String), message_key String, stream_seq UInt64, item_index UInt32, item String) ENGINE = ReplicatedReplacingMergeTree ORDER BY (project, issue_key, published_at, stream, message_key, item_index)`
)

// fakeSchema is each table as its statement above defines it.
var fakeSchema = func() map[string]*fakeTable {
	schema := map[string]*fakeTable{}
	for _, ddl := range []string{fakeBusDDL, fakeGapsDDL, fakeMarksDDL, fakeItemsDDL} {
		table, err := parseFakeDDL(ddl)
		if err != nil {
			panic(err)
		}
		schema[table.name] = table
	}
	return schema
}()

// fakeMarksColumns is the column list of the writer's mark reads: every column of the mark row,
// in the table's order.
var fakeMarksColumns = fakeSchema[fakeMarks].columnList()

// The statements of the writer's contract, spelled here rather than taken from the writer, so a
// writer that sends another text fails against the fakes. A read's values arrive as param_<name>
// URL arguments.
const (
	fakeIdentifyStatement      = "SELECT getMacro('replica')"
	fakeReplicaReadStatement   = "SELECT table, total_replicas, active_replicas, is_session_expired, queue_size, replica_is_active FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items') FORMAT JSONEachRow"
	fakeThroughsStatement      = "SELECT DISTINCT through, through_key, created FROM events.writer_marks WHERE stream = {key:String} ORDER BY through DESC LIMIT 512"
	fakeThroughsBelowStatement = "SELECT DISTINCT through, through_key, created FROM events.writer_marks WHERE stream = {key:String} AND through < {below:UInt64} ORDER BY through DESC LIMIT 512"
	fakeKeysStatement          = "SELECT m.stream AS stream, max(m.seen) AS seen, argMax(m.seen_key, m.seen) AS seen_key FROM events.writer_marks AS m WHERE startsWith(m.stream, {prefix:String}) GROUP BY m.stream FORMAT JSONEachRow"
	fakeBusLookupStatement     = "SELECT message_key FROM events.bus WHERE stream = {name:String} AND message_key IN ({keys:Array(String)}) FORMAT JSONEachRow"
	fakeGapLookupStatement     = "SELECT stream, first_seq, last_seq, reason FROM events.gaps WHERE (stream, first_seq, last_seq, reason) IN ({rows:Array(Tuple(String, UInt64, UInt64, String))}) FORMAT JSONEachRow"
	// fakeLookupLimit is the most keys one canary lookup names, the most through values one read
	// of a walk page's marks names, and the LIMIT of a walk page.
	fakeLookupLimit = 512
)

var (
	fakeMarksAtStatement    = "SELECT " + fakeMarksColumns + " FROM events.writer_marks WHERE stream = {key:String} AND through IN ({throughs:Array(UInt64)}) ORDER BY through DESC, at DESC FORMAT JSONEachRow"
	fakeNewestMarkStatement = "SELECT " + fakeMarksColumns + " FROM events.writer_marks WHERE stream = {key:String} ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow"
	fakeNewerSeenStatement  = "SELECT " + fakeMarksColumns + " FROM events.writer_marks WHERE stream = {key:String} AND at > {at:DateTime64(3, 'UTC')} ORDER BY seen DESC LIMIT 1 FORMAT JSONEachRow"
)

// The kinds of request a fake replica counts, for requests. fakeMarksRead counts every read of
// events.writer_marks, beside the kind of each.
const (
	fakeIdentify       = "identify"
	fakeReplicaRead    = "replica read"
	fakeMarksRead      = "marks read"
	fakeThroughsRead   = "walk page"
	fakeMarksAtRead    = "marks of a walk page"
	fakeNewestMarkRead = "newest mark"
	fakeNewerSeenRead  = "newer seen"
	fakeKeysRead       = "keys"
	fakeBusLookup      = "bus canary lookup"
	fakeGapLookup      = "gap canary lookup"
	fakeOptimize       = "optimize"
)

// fakeDisplayHeader is ClickHouse's own header, spelled here rather than taken from the writer, so
// a writer that reads another header fails against the fakes.
const fakeDisplayHeader = "X-ClickHouse-Server-Display-Name"

// fakeDefaults are ClickHouse 26.8's defaults of the settings the fakes act on, which a request
// or the cluster's profile overrides.
var fakeDefaults = map[string]string{
	"async_insert":                     "1",
	"deduplicate_insert":               "enable",
	"insert_quorum":                    "0",
	"insert_quorum_parallel":           "1",
	"insert_quorum_timeout":            "600000",
	"materialized_views_ignore_errors": "0",
}

var (
	fakeInsertQuery   = regexp.MustCompile(`^INSERT INTO events\.(bus|gaps|writer_marks) FORMAT JSONEachRow$`)
	fakeOptimizeQuery = regexp.MustCompile(`^OPTIMIZE TABLE events\.(\w+) FINAL$`)
	fakeDDLPattern    = regexp.MustCompile(`^CREATE TABLE IF NOT EXISTS events\.(\w+) \((.*)\) ENGINE = \w+(?:\(\))? ORDER BY \(([^)]*)\)(?: TTL toDateTime\((\w+)\) \+ INTERVAL (\d+) (SECOND|MINUTE|HOUR|DAY))?$`)
	fakeDateTime64    = regexp.MustCompile(`^DateTime64\(([0-9]), 'UTC'\)$`)
	// fakeGapTuple is one ('<key>',<f>,<l>,'<reason>') of the gap canary lookup's rows parameter.
	fakeGapTuple = regexp.MustCompile(`^\(('(?:[^'\\]|\\.)*'),(\d+),(\d+),('(?:[^'\\]|\\.)*')\)`)
)

// fakeKind is how the fakes hold a column's values: string, uint64, time.Time or []string.
type fakeKind int

const (
	fakeText fakeKind = iota
	fakeUInt
	fakeTime
	fakeTexts
)

type fakeColumn struct {
	name         string
	kind         fakeKind
	digits       int
	materialized bool
}

type fakeTable struct {
	name      string
	columns   []fakeColumn
	orderBy   []string
	ttlColumn string
	ttl       time.Duration
}

// fakeNormalDDL collapses a statement's whitespace, so a statement written over several lines
// reads as the one-line form.
func fakeNormalDDL(ddl string) string {
	ddl = strings.Join(strings.Fields(ddl), " ")
	ddl = strings.ReplaceAll(strings.ReplaceAll(ddl, "( ", "("), " )", ")")
	return strings.TrimSuffix(ddl, ";")
}

// parseFakeDDL reads a CREATE TABLE statement of the forms the fakes model. A column kind,
// default or setting outside them is refused, so a schema change the fakes cannot follow fails
// loudly.
func parseFakeDDL(ddl string) (*fakeTable, error) {
	match := fakeDDLPattern.FindStringSubmatch(fakeNormalDDL(ddl))
	if match == nil {
		return nil, fmt.Errorf("the fakes do not model the statement %q", ddl)
	}
	table := &fakeTable{name: match[1], orderBy: strings.Split(match[3], ", ")}
	for _, item := range fakeSplitTopLevel(match[2]) {
		name, def, _ := strings.Cut(item, " ")
		column := fakeColumn{name: name}
		if typ, _, found := strings.Cut(def, " MATERIALIZED "); found {
			def, column.materialized = typ, true
		}
		var err error
		if column.kind, column.digits, err = fakeKindOf(def); err != nil {
			return nil, fmt.Errorf("events.%s.%s: %w", table.name, name, err)
		}
		table.columns = append(table.columns, column)
	}
	for _, name := range table.orderBy {
		if _, ok := table.column(name); !ok {
			return nil, fmt.Errorf("events.%s orders by %q, which is no column", table.name, name)
		}
	}
	if match[4] != "" {
		n, _ := strconv.Atoi(match[5])
		unit := map[string]time.Duration{"SECOND": time.Second, "MINUTE": time.Minute, "HOUR": time.Hour, "DAY": 24 * time.Hour}[match[6]]
		table.ttlColumn, table.ttl = match[4], time.Duration(n)*unit
		if column, ok := table.column(table.ttlColumn); !ok || column.kind != fakeTime {
			return nil, fmt.Errorf("events.%s's TTL reads %q, which is no DateTime64 column", table.name, table.ttlColumn)
		}
	}
	return table, nil
}

// fakeSplitTopLevel splits a list at the commas outside parentheses and string literals.
func fakeSplitTopLevel(list string) []string {
	var items []string
	depth, quoted, start := 0, false, 0
	for i := 0; i < len(list); i++ {
		switch c := list[i]; {
		case quoted && c == '\\':
			i++
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			items = append(items, strings.TrimSpace(list[start:i]))
			start = i + 1
		}
	}
	return append(items, strings.TrimSpace(list[start:]))
}

func fakeKindOf(typ string) (fakeKind, int, error) {
	inner := typ
	if wrapped, ok := strings.CutPrefix(inner, "LowCardinality("); ok {
		inner = strings.TrimSuffix(wrapped, ")")
	}
	switch {
	case inner == "String" || strings.HasPrefix(inner, "FixedString("):
		return fakeText, 0, nil
	case inner == "UInt8" || inner == "UInt16" || inner == "UInt32" || inner == "UInt64":
		return fakeUInt, 0, nil
	case inner == "Array(String)" || inner == "Array(LowCardinality(String))":
		return fakeTexts, 0, nil
	}
	if match := fakeDateTime64.FindStringSubmatch(inner); match != nil {
		digits, _ := strconv.Atoi(match[1])
		return fakeTime, digits, nil
	}
	return 0, 0, fmt.Errorf("the fakes do not model the type %q", typ)
}

func (tb *fakeTable) column(name string) (fakeColumn, bool) {
	for _, column := range tb.columns {
		if column.name == name {
			return column, true
		}
	}
	return fakeColumn{}, false
}

// columnList is the table's columns, comma-separated in the table's order.
func (tb *fakeTable) columnList() string {
	names := make([]string, len(tb.columns))
	for i, column := range tb.columns {
		names[i] = column.name
	}
	return strings.Join(names, ", ")
}

// fakeRow is one row, each column's value of its kind.
type fakeRow map[string]any

func (row fakeRow) textOf(name string) string {
	value, _ := row[name].(string)
	return value
}

func (row fakeRow) uintOf(name string) uint64 {
	value, _ := row[name].(uint64)
	return value
}

func (row fakeRow) timeOf(name string) time.Time {
	value, _ := row[name].(time.Time)
	return value
}

func (row fakeRow) textsOf(name string) []string {
	value, _ := row[name].([]string)
	return value
}

// fakeTimeLayout is how toString writes a DateTime64 of digits fractional digits.
func fakeTimeLayout(digits int) string {
	if digits == 0 {
		return "2006-01-02 15:04:05"
	}
	return "2006-01-02 15:04:05." + strings.Repeat("0", digits)
}

// fakeTruncate cuts t to a DateTime64 of digits fractional digits.
func fakeTruncate(t time.Time, digits int) time.Time {
	step := time.Nanosecond
	for range 9 - digits {
		step *= 10
	}
	return t.Truncate(step)
}

// text is a value as ClickHouse's toString writes it.
func (column fakeColumn) text(value any) string {
	switch column.kind {
	case fakeUInt:
		n, _ := value.(uint64)
		return strconv.FormatUint(n, 10)
	case fakeTime:
		t, _ := value.(time.Time)
		return t.UTC().Format(fakeTimeLayout(column.digits))
	case fakeTexts:
		list, _ := value.([]string)
		return string(fakeJSON(append([]string{}, list...)))
	}
	text, _ := value.(string)
	return text
}

// decode reads a JSONEachRow value into the column's kind: a UInt as a number or a decimal string,
// a DateTime64 as a "2006-01-02 15:04:05" string with any fraction, which the column's precision
// truncates.
func (column fakeColumn) decode(value any) (any, error) {
	switch column.kind {
	case fakeUInt:
		var digits string
		switch v := value.(type) {
		case json.Number:
			digits = v.String()
		case string:
			digits = v
		}
		n, err := strconv.ParseUint(digits, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %v is no UInt", column.name, value)
		}
		return n, nil
	case fakeTime:
		text, ok := value.(string)
		t, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", text, time.UTC)
		if !ok || err != nil {
			return nil, fmt.Errorf("%s: %v is no DateTime64 string", column.name, value)
		}
		return fakeTruncate(t, column.digits), nil
	case fakeTexts:
		list, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("%s: %v is no array", column.name, value)
		}
		texts := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s: %v holds a non-string", column.name, value)
			}
			texts = append(texts, text)
		}
		return texts, nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("%s: %v is no string", column.name, value)
	}
	return text, nil
}

// parseRows reads an insert's JSONEachRow body. Each row must carry every column but the
// MATERIALIZED ones, and no other key; bus rows get their message_key as the table computes it.
func (tb *fakeTable) parseRows(body []byte) ([]fakeRow, error) {
	var rows []fakeRow
	for _, line := range bytes.Split(body, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()
		var fields map[string]any
		if err := decoder.Decode(&fields); err != nil {
			return nil, fmt.Errorf("row %d: %w", len(rows)+1, err)
		}
		if decoder.More() {
			return nil, fmt.Errorf("row %d: more than one object on its line", len(rows)+1)
		}
		row := fakeRow{}
		for _, column := range tb.columns {
			value, sent := fields[column.name]
			delete(fields, column.name)
			switch {
			case column.materialized && sent:
				return nil, fmt.Errorf("row %d sends the MATERIALIZED column %s", len(rows)+1, column.name)
			case column.materialized:
				continue
			case !sent:
				return nil, fmt.Errorf("row %d lacks the column %s", len(rows)+1, column.name)
			}
			decoded, err := column.decode(value)
			if err != nil {
				return nil, fmt.Errorf("row %d: %w", len(rows)+1, err)
			}
			row[column.name] = decoded
		}
		if len(fields) > 0 {
			return nil, fmt.Errorf("row %d sends %v, which events.%s has no column of", len(rows)+1, slices.Sorted(maps.Keys(fields)), tb.name)
		}
		if tb.name == fakeBus {
			row["message_key"] = contractKey(row.textOf("subject"), row.timeOf("published_at"), row.textOf("raw"))
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// fakeNumbers says how a JSON line writes UInt64 and DateTime64 values.
type fakeNumbers int

const (
	// fakeInsertForm writes UInt64 as numbers, as an insert body does.
	fakeInsertForm fakeNumbers = iota
	// fakeAnswerForm writes UInt64 as strings, as ClickHouse 26.8's JSONEachRow answer does by
	// default (output_format_json_quote_64bit_integers).
	fakeAnswerForm
)

// line writes row as one JSONEachRow line of every column but the MATERIALIZED ones.
func (tb *fakeTable) line(row fakeRow, numbers fakeNumbers) []byte {
	var line bytes.Buffer
	line.WriteByte('{')
	for _, column := range tb.columns {
		if column.materialized {
			continue
		}
		if line.Len() > 1 {
			line.WriteByte(',')
		}
		line.Write(fakeJSON(column.name))
		line.WriteByte(':')
		switch {
		case column.kind == fakeTexts:
			line.WriteString(column.text(row[column.name]))
		case column.kind == fakeUInt && numbers == fakeInsertForm:
			line.WriteString(column.text(row[column.name]))
		default:
			line.Write(fakeJSON(column.text(row[column.name])))
		}
	}
	line.WriteString("}\n")
	return line.Bytes()
}

// fakeBody is an insert body of rows into table.
func fakeBody(table string, rows ...fakeRow) string {
	var body []byte
	for _, row := range rows {
		body = append(body, fakeSchema[table].line(row, fakeInsertForm)...)
	}
	return string(body)
}

func fakeJSON(value any) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

// key is a row's sorting key, which collapses rows in FINAL and in a merge.
func (tb *fakeTable) key(row fakeRow) string {
	parts := make([]string, len(tb.orderBy))
	for i, name := range tb.orderBy {
		column, _ := tb.column(name)
		parts[i] = column.text(row[name])
	}
	return strings.Join(parts, "\x00")
}

func (tb *fakeTable) compare(a, b fakeRow) int {
	for _, name := range tb.orderBy {
		column, _ := tb.column(name)
		var order int
		switch column.kind {
		case fakeUInt:
			order = cmp.Compare(a.uintOf(name), b.uintOf(name))
		case fakeTime:
			order = a.timeOf(name).Compare(b.timeOf(name))
		default:
			order = strings.Compare(column.text(a[name]), column.text(b[name]))
		}
		if order != 0 {
			return order
		}
	}
	return 0
}

// final collapses the rows of parts, oldest part first, as ReplacingMergeTree with no version
// column does: of the rows with one sorting key, the last inserted stays.
func (tb *fakeTable) final(parts []*fakePart) []fakeRow {
	newest := map[string]fakeRow{}
	for _, part := range parts {
		for _, row := range part.rows {
			newest[tb.key(row)] = row
		}
	}
	rows := slices.Collect(maps.Values(newest))
	slices.SortFunc(rows, tb.compare)
	return rows
}

// contractKey derives message_key as the plan's contract and the test schema do: the hex SHA-256
// of the subject, the stream timestamp in Unix nanoseconds and the raw bytes, joined by newlines.
func contractKey(subject string, published time.Time, raw string) string {
	sum := sha256.Sum256([]byte(subject + "\n" + strconv.FormatInt(published.UnixNano(), 10) + "\n" + raw))
	return hex.EncodeToString(sum[:])
}

// fakeItemsOf is the events.bus_items rows events.bus_items_mv writes for bus rows, one item per
// message, the item its raw bytes.
func fakeItemsOf(rows []fakeRow) []fakeRow {
	items := make([]fakeRow, len(rows))
	for i, row := range rows {
		items[i] = fakeRow{"project": "", "issue_key": "", "kind": "", "published_at": row["published_at"], "stream": row["stream"], "message_key": row["message_key"], "stream_seq": row["stream_seq"], "item_index": uint64(0), "item": row["raw"]}
	}
	return items
}

// fakePart is a part of one table: an insert's rows, numbered by the block the table allocated
// it, or a merge of parts, which covers each block it merged.
type fakePart struct {
	id      uint64
	covered []uint64
	rows    []fakeRow
}

func (p *fakePart) last() uint64 { return p.covered[len(p.covered)-1] }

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

// fakeException answers as ClickHouse refuses a request: with its exception code in a header and
// in the body.
func fakeException(w http.ResponseWriter, code int, name, message string) {
	status := http.StatusInternalServerError
	switch code {
	case 497:
		status = http.StatusForbidden
	case 62, 117:
		status = http.StatusBadRequest
	}
	w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(code))
	http.Error(w, fmt.Sprintf("Code: %d. DB::Exception: %s. (%s)", code, message, name), status)
}

// fakeHangUp closes the request's connection with no answer, as a replica that is down does.
func fakeHangUp(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	http.Error(w, "replica down", http.StatusServiceUnavailable)
}

func (r *fakeReplica) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c := r.cluster
	defer c.lock()()
	if r.isDown {
		fakeHangUp(w)
		return
	}
	c.settle()
	w.Header().Set(fakeDisplayHeader, r.display)
	query, statement := req.URL.Query().Get("query"), string(body)
	if query != "" {
		if match := fakeInsertQuery.FindStringSubmatch(query); match != nil {
			r.insert(w, req, match[1], body)
			return
		}
		r.outsideContract(w, req, query, statement)
		return
	}
	if r.answerRead(w, req, statement) {
		return
	}
	if match := fakeOptimizeQuery.FindStringSubmatch(statement); match != nil && slices.Contains(fakeTableNames, match[1]) {
		r.answered[fakeOptimize]++
		r.optimize(w, match[1])
		return
	}
	r.outsideContract(w, req, query, statement)
}

// outsideContract answers a request the writer's contract does not name, and fails the test. It
// names the request's method, URI, client address and headers, so a request that no part of the
// test sent shows where it came from.
func (r *fakeReplica) outsideContract(w http.ResponseWriter, req *http.Request, query, statement string) {
	r.cluster.t.Errorf("fake replica %s: request outside the contract: query %q, body %q (method %s, URI %q, from %s, headers %v)", r.name, query, statement, req.Method, req.RequestURI, req.RemoteAddr, req.Header)
	fakeException(w, 62, "SYNTAX_ERROR", "the fake replicas answer only the writer's contract")
}

// answerRead answers a read of the contract, and reports whether statement and its parameters
// are one. The caller holds the cluster's lock.
func (r *fakeReplica) answerRead(w http.ResponseWriter, req *http.Request, statement string) bool {
	switch statement {
	case fakeIdentifyStatement:
		if _, ok := fakeParams(req); ok {
			r.answered[fakeIdentify]++
			fmt.Fprintln(w, r.name)
			return true
		}
	case fakeReplicaReadStatement:
		if _, ok := fakeParams(req); ok {
			r.answered[fakeReplicaRead]++
			r.answerReplicas(w)
			return true
		}
	case fakeThroughsStatement, fakeThroughsBelowStatement:
		names := []string{"key"}
		if statement == fakeThroughsBelowStatement {
			names = append(names, "below")
		}
		params, ok := fakeParams(req, names...)
		key, keyOK := fakeParamText(params["key"])
		below := uint64(math.MaxUint64)
		if statement == fakeThroughsBelowStatement {
			var belowOK bool
			below, belowOK = fakeParamUint(params["below"])
			keyOK = keyOK && belowOK
		}
		if ok && keyOK {
			r.answered[fakeMarksRead]++
			r.answered[fakeThroughsRead]++
			r.answerThroughs(w, key, below)
			return true
		}
	case fakeMarksAtStatement:
		params, ok := fakeParams(req, "key", "throughs")
		key, keyOK := fakeParamText(params["key"])
		throughs, throughsOK := fakeParamUints(params["throughs"])
		if ok && keyOK && throughsOK && len(throughs) <= fakeLookupLimit {
			r.answered[fakeMarksRead]++
			r.answered[fakeMarksAtRead]++
			r.answerMarks(w, key, func(row fakeRow) bool { return slices.Contains(throughs, row.uintOf("through")) }, fakeByThroughThenAt)
			return true
		}
	case fakeNewestMarkStatement:
		params, ok := fakeParams(req, "key")
		if key, keyOK := fakeParamText(params["key"]); ok && keyOK {
			r.answered[fakeMarksRead]++
			r.answered[fakeNewestMarkRead]++
			r.answerMarks(w, key, func(fakeRow) bool { return true }, fakeNewestFirst)
			return true
		}
	case fakeNewerSeenStatement:
		params, ok := fakeParams(req, "key", "at")
		key, keyOK := fakeParamText(params["key"])
		at, atOK := fakeParamMillis(params["at"])
		if ok && keyOK && atOK {
			r.answered[fakeMarksRead]++
			r.answered[fakeNewerSeenRead]++
			r.answerMarks(w, key, func(row fakeRow) bool { return row.timeOf("at").After(at) }, fakeHighestSeen)
			return true
		}
	case fakeKeysStatement:
		params, ok := fakeParams(req, "prefix")
		prefix, prefixOK := fakeParamText(params["prefix"])
		if ok && prefixOK && len(prefix) >= 2 && strings.HasSuffix(prefix, "@") {
			r.answered[fakeMarksRead]++
			r.answered[fakeKeysRead]++
			r.answerKeys(w, prefix)
			return true
		}
	case fakeBusLookupStatement:
		params, ok := fakeParams(req, "name", "keys")
		stream, streamOK := fakeParamText(params["name"])
		keys, keysOK := fakeParamTexts(params["keys"])
		if ok && streamOK && keysOK && len(keys) <= fakeLookupLimit {
			r.answered[fakeBusLookup]++
			for _, part := range r.orderedParts(fakeBus) {
				for _, row := range part.rows {
					if row.textOf("stream") == stream && slices.Contains(keys, row.textOf("message_key")) {
						fmt.Fprintf(w, "{\"message_key\":%s}\n", fakeJSON(row.textOf("message_key")))
					}
				}
			}
			return true
		}
	case fakeGapLookupStatement:
		params, ok := fakeParams(req, "rows")
		if gaps, gapsOK := fakeParamGapRows(params["rows"]); ok && gapsOK && len(gaps) <= fakeLookupLimit {
			r.answered[fakeGapLookup]++
			for _, part := range r.orderedParts(fakeGaps) {
				for _, row := range part.rows {
					gap := fakeGap{Stream: row.textOf("stream"), First: row.uintOf("first_seq"), Last: row.uintOf("last_seq"), Reason: row.textOf("reason")}
					if slices.Contains(gaps, gap) {
						fmt.Fprintf(w, "{\"stream\":%s,\"first_seq\":\"%d\",\"last_seq\":\"%d\",\"reason\":%s}\n", fakeJSON(gap.Stream), gap.First, gap.Last, fakeJSON(gap.Reason))
					}
				}
			}
			return true
		}
	}
	return false
}

// marksOf is every row of events.writer_marks the replica holds under key, unmerged, oldest part
// first. The caller holds the cluster's lock.
func (r *fakeReplica) marksOf(key string) []fakeRow {
	var rows []fakeRow
	for _, part := range r.orderedParts(fakeMarks) {
		for _, row := range part.rows {
			if row.textOf("stream") == key {
				rows = append(rows, row)
			}
		}
	}
	return rows
}

// answerThroughs answers a page of the walk: the distinct (through, through_key, created) of
// key's marks below below, from the highest through down, at most fakeLookupLimit of them, in
// TabSeparated lines, since the statement names no format.
func (r *fakeReplica) answerThroughs(w http.ResponseWriter, key string, below uint64) {
	type anchor struct {
		through uint64
		key     string
		created int64
	}
	held := map[anchor]bool{}
	var anchors []anchor
	for _, row := range r.marksOf(key) {
		a := anchor{row.uintOf("through"), row.textOf("through_key"), row.timeOf("created").UnixNano()}
		if a.through < below && !held[a] {
			held[a] = true
			anchors = append(anchors, a)
		}
	}
	slices.SortFunc(anchors, func(a, b anchor) int {
		return cmp.Or(cmp.Compare(b.through, a.through), cmp.Compare(a.key, b.key), cmp.Compare(a.created, b.created))
	})
	created, _ := fakeSchema[fakeMarks].column("created")
	for _, a := range anchors[:min(len(anchors), fakeLookupLimit)] {
		fmt.Fprintf(w, "%d\t%s\t%s\n", a.through, fakeTSV(a.key), created.text(time.Unix(0, a.created)))
	}
}

// fakeMarkOrder is the order a marks read answers in, and whether it answers only the first.
type fakeMarkOrder int

const (
	// fakeByThroughThenAt is ORDER BY through DESC, at DESC.
	fakeByThroughThenAt fakeMarkOrder = iota
	// fakeNewestFirst is ORDER BY at DESC LIMIT 1.
	fakeNewestFirst
	// fakeHighestSeen is ORDER BY seen DESC LIMIT 1.
	fakeHighestSeen
)

// answerMarks answers a read of key's marks that keep holds, in order. Rows that tie keep their
// insert order, the later first.
func (r *fakeReplica) answerMarks(w http.ResponseWriter, key string, keep func(fakeRow) bool, order fakeMarkOrder) {
	var rows []fakeRow
	for _, row := range slices.Backward(r.marksOf(key)) {
		if keep(row) {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b fakeRow) int {
		switch order {
		case fakeHighestSeen:
			return cmp.Compare(b.uintOf("seen"), a.uintOf("seen"))
		case fakeNewestFirst:
			return b.timeOf("at").Compare(a.timeOf("at"))
		}
		return cmp.Or(cmp.Compare(b.uintOf("through"), a.uintOf("through")), b.timeOf("at").Compare(a.timeOf("at")))
	})
	if order != fakeByThroughThenAt {
		rows = rows[:min(len(rows), 1)]
	}
	for _, row := range rows {
		_, _ = w.Write(fakeSchema[fakeMarks].line(row, fakeAnswerForm))
	}
}

// answerKeys answers the keys read: per key under prefix, the highest seen of its marks and that
// row's seen_key, sorted by key.
func (r *fakeReplica) answerKeys(w http.ResponseWriter, prefix string) {
	type highest struct {
		seen    uint64
		seenKey string
	}
	keys := map[string]highest{}
	for _, part := range r.orderedParts(fakeMarks) {
		for _, row := range part.rows {
			stream := row.textOf("stream")
			if !strings.HasPrefix(stream, prefix) {
				continue
			}
			if held, ok := keys[stream]; !ok || row.uintOf("seen") > held.seen {
				keys[stream] = highest{row.uintOf("seen"), row.textOf("seen_key")}
			}
		}
	}
	for _, stream := range slices.Sorted(maps.Keys(keys)) {
		fmt.Fprintf(w, "{\"stream\":%s,\"seen\":\"%d\",\"seen_key\":%s}\n", fakeJSON(stream), keys[stream].seen, fakeJSON(keys[stream].seenKey))
	}
}

// answerReplicas answers the replica read. From Keeper, it names every replica of the cluster for
// each table and whether it is active; a replica with no session reads none. queue_size counts
// the parts the replica still lacks of those other replicas hold. The caller holds the cluster's
// lock.
func (r *fakeReplica) answerReplicas(w http.ResponseWriter) {
	if r.readRefused {
		fakeException(w, 497, "ACCESS_DENIED", "events_writer: Not enough privileges. To execute this query, it's necessary to have the grant SELECT(table, total_replicas, active_replicas, is_session_expired, queue_size, replica_is_active) ON system.replicas")
		return
	}
	expired, active, live := uint8(1), map[string]uint8{}, 0
	if r.live() {
		expired = 0
		for _, x := range r.cluster.replicas {
			if x.live() {
				active[x.name] = 1
			} else if _, named := active[x.name]; !named {
				active[x.name] = 0
			}
		}
	}
	for _, state := range active {
		live += int(state)
	}
	for _, table := range fakeTableNames {
		queued := map[*fakePart]bool{}
		for _, x := range r.cluster.replicas {
			for _, part := range x.parts[table] {
				if x != r && r.lacks(table, part) {
					queued[part] = true
				}
			}
		}
		line := fakeJSON(struct {
			Table   string           `json:"table"`
			Total   int              `json:"total_replicas"`
			Active  int              `json:"active_replicas"`
			Expired uint8            `json:"is_session_expired"`
			Queue   int              `json:"queue_size"`
			Live    map[string]uint8 `json:"replica_is_active"`
		}{table, len(active), live, expired, len(queued), active})
		_, _ = w.Write(append(line, '\n'))
	}
}

// insert applies an insert into a replicated table as ClickHouse 26.8 does. A quorum insert
// first counts the live replicas and, with too few, answers Code 285 having written nothing: the
// sink's onStart calls checkQuorumPrecondition, which throws TOO_FEW_LIVE_REPLICAS, before
// consume writes a part (ClickHouse src/Storages/MergeTree/ReplicatedMergeTreeSink.cpp). Then it
// writes its part on this replica and waits until n replicas hold it; past insert_quorum_timeout
// it answers Code 319 and the part stays. A bus insert's bus_items rows, which
// events.bus_items_mv writes, follow only once bus's own quorum holds, and wait for a quorum of
// their own, whose failure materialized_views_ignore_errors=1 hides. The caller holds the
// cluster's lock, which the wait releases.
func (r *fakeReplica) insert(w http.ResponseWriter, req *http.Request, table string, body []byte) {
	c := r.cluster
	params := req.URL.Query()
	settings := maps.Clone(params)
	settings.Del("query")
	c.log = append(c.log, fakeInsert{Replica: r.name, Table: table, Settings: settings})
	i := len(c.log) - 1
	refuse := func(code int, name, message string) {
		c.log[i].Code = code
		fakeException(w, code, name, message)
	}
	rows, err := fakeSchema[table].parseRows(body)
	if err != nil {
		c.t.Errorf("fake replica %s: insert into events.%s outside the contract: %v", r.name, table, err)
		refuse(117, "INCORRECT_DATA", err.Error())
		return
	}
	quorum, err := strconv.Atoi(c.setting(params, "insert_quorum"))
	if err != nil || quorum < 0 {
		c.t.Errorf("fake replica %s: insert_quorum %q outside the contract", r.name, c.setting(params, "insert_quorum"))
		refuse(117, "INCORRECT_DATA", "insert_quorum is no count")
		return
	}
	c.log[i].Rows, c.log[i].Quorum = len(rows), quorum
	ignoreViewErrors := c.setting(params, "materialized_views_ignore_errors") == "1"
	switch {
	case !r.live():
		refuse(242, "TABLE_IS_READ_ONLY", "Table is in readonly mode: the replica has no Keeper session")
		return
	case r.refused[table], table == fakeBus && r.refused[fakeItems] && !ignoreViewErrors:
		refuse(252, "TOO_MANY_PARTS", "Too many parts in events."+table)
		return
	case quorum > 0 && c.liveReplicas() < quorum:
		refuse(285, "TOO_FEW_LIVE_REPLICAS", fmt.Sprintf("Number of alive replicas (%d) is less than requested quorum (%d/%d)", c.liveReplicas(), quorum, len(c.replicas)))
		return
	case len(rows) == 0:
		return
	}
	if c.setting(params, "deduplicate_insert") != "disable" {
		block := "token:" + params.Get("insert_deduplication_token")
		if !params.Has("insert_deduplication_token") {
			sum := sha256.Sum256(body)
			block = "content:" + hex.EncodeToString(sum[:])
		}
		if c.history[table][block] {
			c.log[i].Deduplicated = true
			return
		}
		c.history[table][block] = true
	}
	part := r.write(table, rows)
	c.log[i].Stored = true
	if quorum == 0 {
		if table == fakeBus && !r.refused[fakeItems] {
			r.write(fakeItems, fakeItemsOf(rows))
		}
		return
	}
	wait := time.Duration(0)
	if ms, err := strconv.Atoi(c.setting(params, "insert_quorum_timeout")); err == nil {
		wait = time.Duration(ms) * time.Millisecond
	}
	if c.quorumWait > 0 {
		wait = c.quorumWait
	}
	answer := func(verdict fakeVerdict, view fakeViewErrors) bool {
		switch {
		case verdict == fakeTakerDown:
			c.log[i].Code = fakeHungUp
			fakeHangUp(w)
		case verdict == fakeClientGone:
			c.log[i].Code = 394
		case verdict == fakeQuorumTimedOut && view == fakeRaiseViewErrors:
			refuse(319, "UNKNOWN_STATUS_OF_INSERT", "Unknown quorum status. Reason: Timeout while waiting for quorum")
		default:
			return true
		}
		return false
	}
	if !answer(r.awaitQuorum(req, table, part, quorum, wait), fakeRaiseViewErrors) || table != fakeBus || r.refused[fakeItems] {
		return
	}
	view := fakeRaiseViewErrors
	if ignoreViewErrors {
		view = fakeIgnoreViewErrors
	}
	answer(r.awaitQuorum(req, fakeItems, r.write(fakeItems, fakeItemsOf(rows)), quorum, wait), view)
}

// fakeViewErrors says whether a quorum failure of a materialized view's insert fails the insert.
type fakeViewErrors int

const (
	fakeRaiseViewErrors fakeViewErrors = iota
	fakeIgnoreViewErrors
)

type fakeVerdict int

const (
	fakeQuorumReached fakeVerdict = iota
	fakeQuorumTimedOut
	fakeTakerDown
	fakeClientGone
)

// awaitQuorum waits until quorum replicas hold part, for at most wait. The caller holds the
// cluster's lock; the wait releases it.
func (r *fakeReplica) awaitQuorum(req *http.Request, table string, part *fakePart, quorum int, wait time.Duration) fakeVerdict {
	c := r.cluster
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		c.settle()
		switch {
		case r.isDown:
			return fakeTakerDown
		case c.holders(table, part) >= quorum:
			return fakeQuorumReached
		}
		changed := c.changed
		c.mu.Unlock()
		var verdict fakeVerdict
		select {
		case <-changed:
			c.mu.Lock()
			continue
		case <-deadline.C:
			verdict = fakeQuorumTimedOut
		case <-c.done:
			verdict = fakeQuorumTimedOut
		case <-req.Context().Done():
			verdict = fakeClientGone
		}
		c.mu.Lock()
		return verdict
	}
}

// optimize runs OPTIMIZE TABLE … FINAL as a replicated merge: every replica's parts of table
// become one part, collapsed by the sorting key, with the rows the table's TTL has expired
// removed. The fakes merge only a table every replica holds alike, which a test arranges by
// letting every replica fetch first. The caller holds the cluster's lock.
func (r *fakeReplica) optimize(w http.ResponseWriter, table string) {
	c := r.cluster
	if !r.live() {
		fakeException(w, 242, "TABLE_IS_READ_ONLY", "Table is in readonly mode: the replica has no Keeper session")
		return
	}
	held := r.blocks[table]
	for _, x := range c.replicas {
		if !maps.Equal(x.blocks[table], held) {
			c.t.Errorf("fake OPTIMIZE TABLE events.%s FINAL: %s holds blocks %v and %s holds %v; the fakes merge only a table every replica holds alike", table, r.name, slices.Sorted(maps.Keys(held)), x.name, slices.Sorted(maps.Keys(x.blocks[table])))
			fakeException(w, 999, "KEEPER_EXCEPTION", "replicas differ")
			return
		}
	}
	if len(held) == 0 {
		return
	}
	tb := fakeSchema[table]
	rows := tb.final(r.orderedParts(table))
	if ttl := c.ttl(table); ttl > 0 {
		now := time.Now()
		rows = slices.DeleteFunc(rows, func(row fakeRow) bool {
			return !row.timeOf(tb.ttlColumn).Truncate(time.Second).Add(ttl).After(now)
		})
	}
	merged := &fakePart{id: c.next[table], covered: slices.Sorted(maps.Keys(held)), rows: rows}
	c.next[table]++
	for _, x := range c.replicas {
		x.parts[table] = map[uint64]*fakePart{merged.id: merged}
	}
	c.touch()
}

// fakeEscapes are the backslash escapes of ClickHouse's literals and escaped values.
var fakeEscapes = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', '0': 0, 'b': '\b', 'f': '\f'}

// fakeScanLiteral reads a ClickHouse string literal at the start of s.
func fakeScanLiteral(s string) (value, rest string, ok bool) {
	if !strings.HasPrefix(s, "'") {
		return "", s, false
	}
	var out strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i++; i == len(s) {
				return "", s, false
			}
			if escaped, named := fakeEscapes[s[i]]; named {
				out.WriteByte(escaped)
			} else {
				out.WriteByte(s[i])
			}
		case '\'':
			return out.String(), s[i+1:], true
		default:
			out.WriteByte(s[i])
		}
	}
	return "", s, false
}

// fakeParams is a read's query parameters by name, when the request sends exactly names as
// param_<name> URL arguments, each once, and no other argument.
func fakeParams(req *http.Request, names ...string) (map[string]string, bool) {
	sent := req.URL.Query()
	if len(sent) != len(names) {
		return nil, false
	}
	params := map[string]string{}
	for _, name := range names {
		values := sent["param_"+name]
		if len(values) != 1 {
			return nil, false
		}
		params[name] = values[0]
	}
	return params, true
}

// fakeParamText reads a String parameter, whose value ClickHouse takes in its escaped form.
func fakeParamText(value string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			continue
		}
		if i++; i == len(value) {
			return "", false
		}
		if escaped, named := fakeEscapes[value[i]]; named {
			out.WriteByte(escaped)
		} else {
			out.WriteByte(value[i])
		}
	}
	return out.String(), true
}

// fakeParamUint reads a UInt64 parameter.
func fakeParamUint(value string) (uint64, bool) {
	n, err := strconv.ParseUint(value, 10, 64)
	return n, err == nil
}

// fakeParamMillis reads a DateTime64(3, 'UTC') parameter.
func fakeParamMillis(value string) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", value, time.UTC)
	return fakeTruncate(t, 3), err == nil
}

// fakeParamList reads a non-empty array parameter, [item,item,…], each item read by item.
func fakeParamList(value string, item func(string) (rest string, ok bool)) bool {
	rest, ok := strings.CutPrefix(value, "[")
	if !ok {
		return false
	}
	for {
		if rest, ok = item(rest); !ok {
			return false
		}
		var more bool
		if rest, more = strings.CutPrefix(rest, ","); !more {
			return rest == "]"
		}
	}
}

// fakeParamTexts reads an Array(String) parameter.
func fakeParamTexts(value string) ([]string, bool) {
	var texts []string
	ok := fakeParamList(value, func(s string) (string, bool) {
		text, rest, ok := fakeScanLiteral(s)
		texts = append(texts, text)
		return rest, ok
	})
	return texts, ok
}

// fakeParamUints reads an Array(UInt64) parameter.
func fakeParamUints(value string) ([]uint64, bool) {
	var values []uint64
	ok := fakeParamList(value, func(s string) (string, bool) {
		end := strings.IndexAny(s, ",]")
		if end < 0 {
			return s, false
		}
		n, ok := fakeParamUint(s[:end])
		values = append(values, n)
		return s[end:], ok
	})
	return values, ok
}

// fakeParamGapRows reads the gap canary lookup's Array(Tuple(String, UInt64, UInt64, String)).
func fakeParamGapRows(value string) ([]fakeGap, bool) {
	var gaps []fakeGap
	ok := fakeParamList(value, func(s string) (string, bool) {
		match := fakeGapTuple.FindStringSubmatch(s)
		if match == nil {
			return s, false
		}
		stream, _, _ := fakeScanLiteral(match[1])
		reason, _, _ := fakeScanLiteral(match[4])
		first, _ := strconv.ParseUint(match[2], 10, 64)
		last, _ := strconv.ParseUint(match[3], 10, 64)
		gaps = append(gaps, fakeGap{Stream: stream, First: first, Last: last, Reason: reason})
		return s[len(match[0]):], true
	})
	return gaps, ok
}

// fakeTSV is a String as a TabSeparated answer writes it.
func fakeTSV(value string) string {
	return strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`).Replace(value)
}

// The helpers below drive the writer itself over the fakes.

// startWriter runs the writer's command against natsURL and the replicas, in that order, and
// returns a stop that waits for it to end.
func startWriter(t *testing.T, natsURL string, replicas ...*fakeReplica) (stop func()) {
	t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		if urls[i] = replica.URL(); urls[i] == "" {
			t.Fatalf("replica %s has no address to list", replica.name)
		}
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
