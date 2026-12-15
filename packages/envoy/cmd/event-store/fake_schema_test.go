//go:build unix

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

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

// fakeSchemaFile is the store's own schema, which the live stack loads and the fakes take each
// table's columns, sorting key and TTL from.
const fakeSchemaFile = "testdata/events_0001_bus.sql"

// fakeSchema is each table of fakeTableNames as fakeSchemaFile creates it.
var fakeSchema = func() map[string]*fakeTable {
	statements, err := readStatements(fakeSchemaFile)
	if err != nil {
		panic(err)
	}
	schema := map[string]*fakeTable{}
	for _, statement := range statements {
		rest, found := strings.CutPrefix(fakeNormalDDL(statement), "CREATE TABLE IF NOT EXISTS events.")
		if name, _, _ := strings.Cut(rest, " "); !found || !slices.Contains(fakeTableNames, name) {
			continue
		}
		table, err := parseFakeDDL(statement)
		if err != nil {
			panic(fmt.Errorf("%s: %w", fakeSchemaFile, err))
		}
		schema[table.name] = table
	}
	for _, name := range fakeTableNames {
		if schema[name] == nil {
			panic(fmt.Sprintf("%s creates no events.%s", fakeSchemaFile, name))
		}
	}
	return schema
}()

// readStatements reads a schema file's statements, its comment lines left out.
func readStatements(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var statements []string
	for chunk := range strings.SplitSeq(string(data), ";") {
		var lines []string
		for line := range strings.SplitSeq(chunk, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				lines = append(lines, line)
			}
		}
		if statement := strings.TrimSpace(strings.Join(lines, "\n")); statement != "" {
			statements = append(statements, statement)
		}
	}
	return statements, nil
}

// fakeMarksColumns is the column list of the writer's mark reads: every column of the mark row,
// in the table's order.
var fakeMarksColumns = fakeSchema[fakeMarks].columnList()

// The statements of the writer's contract, spelled here rather than taken from the writer, so a
// writer that sends another text fails against the fakes. A read's values arrive as param_<name>
// URL arguments.
const (
	fakeIdentifyStatement      = "SELECT getMacro('replica')"
	fakeReplicaReadStatement   = "SELECT table, total_replicas, active_replicas, is_session_expired, queue_size, replica_is_active FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items') FORMAT JSONEachRow"
	fakeThroughsStatement      = "SELECT DISTINCT through FROM events.writer_marks WHERE stream = {key:String} ORDER BY through DESC LIMIT 512"
	fakeThroughsBelowStatement = "SELECT DISTINCT through FROM events.writer_marks WHERE stream = {key:String} AND through < {below:UInt64} ORDER BY through DESC LIMIT 512"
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
