package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fillTrace is a pgx.QueryTracer on the projection store's pools: it records every statement a
// connection sends, by backend, in order, and runs a test's hooks at a statement's start. A
// statement a hook itself sends (traceProbe) is not recorded.
type fillTrace struct {
	mu         sync.Mutex
	statements []tracedStatement
	onStart    func(ctx context.Context, conn *pgx.Conn, sql string)
}

// tracedStatement is one statement a connection sent: its backend, its text and how it ended.
type tracedStatement struct {
	pid uint32
	sql string
	err error
}

type (
	traceProbe struct{}
	traceIndex struct{}
)

func (tr *fillTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(traceProbe{}) != nil {
		return ctx
	}
	tr.mu.Lock()
	tr.statements = append(tr.statements, tracedStatement{pid: conn.PgConn().PID(), sql: data.SQL})
	index := len(tr.statements) - 1
	onStart := tr.onStart
	tr.mu.Unlock()
	if onStart != nil {
		onStart(ctx, conn, data.SQL)
	}
	return context.WithValue(ctx, traceIndex{}, index)
}

func (tr *fillTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	index, ok := ctx.Value(traceIndex{}).(int)
	if ctx.Value(traceProbe{}) != nil || !ok {
		return
	}
	tr.mu.Lock()
	tr.statements[index].err = data.Err
	tr.mu.Unlock()
}

// setStart replaces the hook every later statement's start runs.
func (tr *fillTrace) setStart(hook func(ctx context.Context, conn *pgx.Conn, sql string)) {
	tr.mu.Lock()
	tr.onStart = hook
	tr.mu.Unlock()
}

// reset forgets the statements recorded so far.
func (tr *fillTrace) reset() {
	tr.mu.Lock()
	tr.statements = nil
	tr.mu.Unlock()
}

// fills is the recorded statements cut into source transactions: each from its BEGIN to its
// COMMIT or ROLLBACK, the last one possibly unfinished.
func (tr *fillTrace) fills() [][]tracedStatement {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var fills [][]tracedStatement
	for _, statement := range tr.statements {
		if statement.sql == fillBegin {
			fills = append(fills, nil)
		}
		if len(fills) > 0 {
			fills[len(fills)-1] = append(fills[len(fills)-1], statement)
		}
	}
	return fills
}

// fillBegin is what pgx sends to begin a READ COMMITTED READ ONLY transaction.
const fillBegin = "begin isolation level read committed read only"

// projectionHarness is a database with every embedded migration applied, the admin store the
// test writes and reads it through, and the store under test, whose connections go through a
// wire relay (DataRow sizes, cuts) and are traced (statements, probes).
type projectionHarness struct {
	t     *testing.T
	admin *Store
	st    *Store
	relay *pgrelay.Relay
	trace *fillTrace
}

func newProjectionHarness(t *testing.T) *projectionHarness {
	t.Helper()
	ctx := context.Background()
	databaseURL := testDatabaseURL(t)
	admin, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if err := admin.MigrateAll(ctx); err != nil {
		t.Fatalf("migrate every embedded migration: %v", err)
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	relay := pgrelay.Start(t, parsed.Host)
	relayURL, err := relay.URL(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	// The sessions' own idle_in_transaction_session_timeout is none (0), a URL's override of
	// store.Open's default, so the 30 s a fill's transaction runs under is the fill's own.
	traced, err := url.Parse(relayURL)
	if err != nil {
		t.Fatal("the relay's URL does not parse")
	}
	query := traced.Query()
	query.Set("idle_in_transaction_session_timeout", "0")
	traced.RawQuery = query.Encode()
	trace := &fillTrace{}
	st, err := Open(ctx, traced.String(), func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return &projectionHarness{t: t, admin: admin, st: st, relay: relay, trace: trace}
}

// in is h for subtest t: the same database, stores, relay and trace, with t as the test its
// helpers fail, since a subtest may not fail its parent.
func (h *projectionHarness) in(t *testing.T) *projectionHarness {
	in := *h
	in.t = t
	return &in
}

// sourceRow is one audit row a test writes directly: a shape no writer of the broker's produces
// (a root string detail, JSON null facts, deep or huge values). detail and facts are JSON text,
// facts nil for SQL NULL; a nil reference is SQL NULL.
type sourceRow struct {
	kind, actor                string
	enrollment, request, grant *string
	detail                     string
	facts                      *string
}

// insert writes row and answers its identity.
func (h *projectionHarness) insert(row sourceRow) audit.ProjectionIdentity {
	h.t.Helper()
	var identity audit.ProjectionIdentity
	if err := h.admin.Pool.QueryRow(context.Background(), `insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail, facts)
		values ($1, $2::text::uuid, $3::text::uuid, $4::text::uuid, $5, $6::text::jsonb, $7::text::jsonb) returning source_generation, at, id`,
		row.kind, row.enrollment, row.request, row.grant, row.actor, row.detail, row.facts).
		Scan(&identity.SourceGeneration, &identity.At, &identity.AuditID); err != nil {
		h.t.Fatalf("insert a fixture audit row: %v", err)
	}
	return identity
}

// storedColumns is the row's columns as PostgreSQL holds them, as the oracle reads them: each
// text column as a JSON string, detail and facts as JSONB's text, a SQL NULL absent.
func (h *projectionHarness) storedColumns(id int64) map[audit.ProjectionSegment]json.RawMessage {
	h.t.Helper()
	var values [auditProjectionSegments]*string
	pointers := make([]any, len(values))
	for i := range values {
		pointers[i] = &values[i]
	}
	if err := h.admin.Pool.QueryRow(context.Background(), `select xact_id::text, kind, enrollment_id::text, request_id::text, grant_id::text,
		actor, detail::text, facts::text from audit where id = $1`, id).Scan(pointers...); err != nil {
		h.t.Fatal(err)
	}
	columns := map[audit.ProjectionSegment]json.RawMessage{}
	for i, value := range values {
		switch {
		case value == nil:
		case audit.ProjectionSegment(i) >= audit.SegmentDetail:
			columns[audit.ProjectionSegment(i)] = json.RawMessage(*value)
		default:
			encoded, err := json.Marshal(*value)
			if err != nil {
				h.t.Fatal(err)
			}
			columns[audit.ProjectionSegment(i)] = encoded
		}
	}
	return columns
}

// read reads identity's whole projection through the store under test, with a FETCH of at most
// fetchRows spans, pure windows of at most pure bytes and caller fills of fill bytes (0 for the
// defaults), and holds every fill to giving its connection back. It answers the bytes, each
// fill's length and the projection.
func (h *projectionHarness) read(identity audit.ProjectionIdentity, redactor audit.Redactor, fetchRows, pure, fill int) ([]byte, []int, *AuditProjection) {
	h.t.Helper()
	ctx := context.Background()
	p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity, redactor)
	if err != nil {
		h.t.Fatal(err)
	}
	p.fetchRows, p.pureWindow = fetchRows, pure
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	buf := make([]byte, fill)
	var out bytes.Buffer
	var fills []int
	for {
		n, done, err := p.Window(ctx, buf)
		if err != nil {
			h.t.Fatalf("fill %d of audit row %d (fetch %d, pure %d, fill %d): %v", len(fills)+1, identity.AuditID, fetchRows, pure, fill, err)
		}
		if acquired := work.Stat().AcquiredConns(); acquired != 0 {
			h.t.Fatalf("a fill returned holding %d work-pool connections", acquired)
		}
		if n == 0 && !done {
			h.t.Fatal("a fill made no progress")
		}
		out.Write(buf[:n])
		fills = append(fills, n)
		if done {
			return out.Bytes(), fills, p
		}
		if len(fills) > 1_000_000 {
			h.t.Fatal("the projection did not finish")
		}
	}
}

// header is the span counts the native helper answers for audit row id, read by the admin store
// outside the source under test, and the native row of each segment's first span.
func (h *projectionHarness) header(id int64) (counts, bases [auditProjectionSegments]int64) {
	h.t.Helper()
	pointers := make([]any, auditProjectionSegments)
	for i := range counts {
		pointers[i] = &counts[i]
	}
	if err := h.admin.Pool.QueryRow(context.Background(), `select p.xact_id_spans, p.kind_spans, p.enrollment_id_spans, p.request_id_spans,
			p.grant_id_spans, p.actor_spans, p.detail_spans, p.facts_spans
		from audit a cross join lateral audit_projection_spans_v1(a.xact_id, a.kind, a.enrollment_id, a.request_id, a.grant_id,
			a.actor, a.detail, a.facts) p
		where a.id = $1 and p.record_kind = 0`, id).Scan(pointers...); err != nil {
		h.t.Fatal(err)
	}
	next := int64(2)
	for i, count := range counts {
		bases[i] = next
		next += count
	}
	return counts, bases
}

// dataRows is the largest DataRow the relay forwarded from each backend in pids, and how many.
func (h *projectionHarness) dataRows(pids map[uint32]bool) (largest int64, rows int) {
	for _, row := range h.relay.DataRows() {
		if pids[row.PID] {
			largest = max(largest, row.Bytes)
			rows++
		}
	}
	return largest, rows
}

// backendState is pg_stat_activity's state of backend pid, "" for no such backend.
func (h *projectionHarness) backendState(pid uint32) string {
	h.t.Helper()
	var state *string
	err := h.admin.Pool.QueryRow(context.Background(), `select state from pg_stat_activity where pid = $1`, int64(pid)).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		h.t.Fatal(err)
	}
	if state == nil {
		return "<null>"
	}
	return *state
}

// fillProbe is what the in-transaction probe read at a fill's DECLARE and at its CLOSE: whether
// the transaction held a transaction ID at either, its idle_in_transaction_session_timeout there,
// and the audit relations' scan counters.
type fillProbe struct {
	pid                  uint32
	xidAtStart, xidAtEnd bool
	idleAtStart          string
	idleAtEnd            string
	scansAtStart         int64
	scansAtEnd           int64
	ended                bool
}

// probeFills makes the DECLARE and CLOSE of cursor (a fill's auditProjectionCursor or a run's
// auditProjectionRunCursor) run, in the source operation's own transaction and before that
// statement, a read of pg_current_xact_id_if_assigned(), of the transaction's
// idle_in_transaction_session_timeout and of its scan counts of audit and its partitions
// (pg_stat_xact_user_tables, which also holds what the backend has not flushed of earlier
// transactions, so a fill's own scans are the difference).
func (h *projectionHarness) probeFills(cursor string) *[]fillProbe {
	probes := &[]fillProbe{}
	var mu sync.Mutex
	h.trace.setStart(func(ctx context.Context, conn *pgx.Conn, sql string) {
		declare, closing := strings.HasPrefix(sql, "declare "+cursor+" "), sql == "close "+cursor
		if !declare && !closing {
			return
		}
		var xid bool
		var idle string
		var scans int64
		if err := conn.QueryRow(context.WithValue(ctx, traceProbe{}, true), `select pg_current_xact_id_if_assigned() is not null,
				current_setting('idle_in_transaction_session_timeout'),
				(select coalesce(sum(t.seq_scan + coalesce(t.idx_scan, 0)), 0)::bigint from pg_stat_xact_user_tables t
				 where t.relid = 'audit'::regclass or t.relid in (select inhrelid from pg_inherits where inhparent = 'audit'::regclass))`,
			pgx.QueryExecModeSimpleProtocol).Scan(&xid, &idle, &scans); err != nil {
			h.t.Errorf("the in-transaction probe: %v", err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if declare {
			*probes = append(*probes, fillProbe{pid: conn.PgConn().PID(), xidAtStart: xid, idleAtStart: idle, scansAtStart: scans})
			return
		}
		last := &(*probes)[len(*probes)-1]
		last.xidAtEnd, last.idleAtEnd, last.scansAtEnd, last.ended = xid, idle, scans, true
	})
	return probes
}

// memorySource is the in-memory span source of package audit's projection tests
// (memorySpanSource, projection_source_test.go), which a test of another package cannot call,
// here over the columns PostgreSQL stored: it decodes JSON without a float conversion, orders keys
// as JSONB does, holds SQL NULL apart from JSON null, and answers ReadSpans in pieces of piece
// bytes and batches of at most batch spans, replaying exactly as a native source does.
type memorySource struct {
	segments     [auditProjectionSegments][]memoryNode
	piece, batch int
}

type memoryNode struct {
	span    audit.ProjectionSpan
	data    []byte
	ordinal int64
}

func newMemorySource(t *testing.T, columns map[audit.ProjectionSegment]json.RawMessage, piece, batch int) *memorySource {
	t.Helper()
	s := &memorySource{piece: piece, batch: batch}
	for segment := range audit.ProjectionSegment(auditProjectionSegments) {
		var ordinal int64
		add := func(kind audit.SpanKind, data []byte, boolean bool) {
			span := audit.ProjectionSpan{Segment: segment, Sequence: int64(len(s.segments[segment])), Piece: -1, Kind: kind, Boolean: boolean}
			pieces := int64(0)
			if kind == audit.SpanKey || kind == audit.SpanString || kind == audit.SpanNumber {
				span.Length, span.PieceBytes = int64(len(data)), piece
				pieces = (span.Length + int64(piece) - 1) / int64(piece)
			}
			s.segments[segment] = append(s.segments[segment], memoryNode{span: span, data: data, ordinal: ordinal})
			ordinal += 1 + pieces
		}
		var walk func(any)
		walk = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				add(audit.SpanObjectOpen, nil, false)
				for _, key := range jsonbKeyOrder(value) {
					add(audit.SpanKey, []byte(key), false)
					walk(value[key])
				}
				add(audit.SpanObjectClose, nil, false)
			case []any:
				add(audit.SpanArrayOpen, nil, false)
				for _, item := range value {
					walk(item)
				}
				add(audit.SpanArrayClose, nil, false)
			case string:
				add(audit.SpanString, []byte(value), false)
			case json.Number:
				add(audit.SpanNumber, []byte(value), false)
			case bool:
				add(audit.SpanBoolean, nil, value)
			case nil:
				add(audit.SpanNull, nil, false)
			}
		}
		if raw, ok := columns[segment]; ok {
			walk(decodeJSON(t, raw))
		} else {
			add(audit.SpanAbsent, nil, false)
		}
		add(audit.SpanEndSegment, nil, false)
	}
	return s
}

func (s *memorySource) ReadSpans(ctx context.Context, at audit.SpanPosition, dst []audit.ProjectionSpan) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if int(at.Segment) >= auditProjectionSegments || at.Ordinal < 0 || len(dst) == 0 {
		return 0, errors.New("memory source: invalid position")
	}
	nodes := s.segments[at.Segment]
	index := sort.Search(len(nodes), func(i int) bool { return nodes[i].ordinal > at.Ordinal }) - 1
	if index < 0 {
		return 0, io.EOF
	}
	n := 0
	for n < min(len(dst), s.batch) && index < len(nodes) {
		node := &nodes[index]
		delta := at.Ordinal - node.ordinal
		if delta == 0 {
			dst[n] = node.span
		} else {
			piece := delta - 1
			offset := piece * int64(s.piece)
			if offset >= int64(len(node.data)) {
				return n, io.EOF
			}
			dst[n] = audit.ProjectionSpan{Segment: at.Segment, Sequence: node.span.Sequence, Piece: piece, Offset: offset, Kind: node.span.Kind,
				Data: node.data[offset:min(offset+int64(s.piece), int64(len(node.data)))]}
		}
		n++
		at.Ordinal++
		if index+1 < len(nodes) && at.Ordinal == nodes[index+1].ordinal {
			index++
		} else if node.span.Kind == audit.SpanEndSegment {
			break
		}
	}
	return n, nil
}

// decodeJSON decodes one bounded JSON value keeping each number's lexeme.
func decodeJSON(t *testing.T, raw []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode a fixture's JSON: %v", err)
	}
	return value
}

// jsonbKeyOrder is an object's keys in JSONB's order: length, then bytes.
func jsonbKeyOrder(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}

// readMemory reads identity's projection from source with pure windows of window bytes.
func readMemory(t *testing.T, identity audit.ProjectionIdentity, source audit.ProjectionSpanSource, redactor audit.Redactor, window int) []byte {
	t.Helper()
	p, err := audit.NewProjection(audit.ProjectionVersion1, identity, source, redactor)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, window)
	var out bytes.Buffer
	for {
		n, done, err := p.Window(context.Background(), buf)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && !done {
			t.Fatal("a window made no progress")
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
	}
}

// canonical renders a bounded JSON value as projection v1 must, independently of the projection
// code: keys in JSONB's order, each number's lexeme as it is, each string as encoding/json writes
// it.
func canonical(t *testing.T, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			out.WriteByte('{')
			for i, key := range jsonbKeyOrder(value) {
				if i > 0 {
					out.WriteByte(',')
				}
				encoded, _ := json.Marshal(key)
				out.Write(encoded)
				out.WriteByte(':')
				walk(value[key])
			}
			out.WriteByte('}')
		case []any:
			out.WriteByte('[')
			for i, item := range value {
				if i > 0 {
					out.WriteByte(',')
				}
				walk(item)
			}
			out.WriteByte(']')
		default:
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			out.Write(encoded)
		}
	}
	walk(decodeJSON(t, raw))
	return out.Bytes()
}

// expectedRow is a whole projected row built from its parts, independently of the projection
// code: the identity's envelope, each text column as a JSON string or null, and detail and facts
// as already rendered.
func expectedRow(t *testing.T, identity audit.ProjectionIdentity, columns map[audit.ProjectionSegment]json.RawMessage, detail, facts []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	fmt.Fprintf(&out, `{"source_generation":%q,"audit_id":%d,"at":%q`, uuid.UUID(identity.SourceGeneration).String(), identity.AuditID, identity.At.UTC().Format(time.RFC3339Nano))
	for i, name := range []string{"xact_id", "kind", "enrollment_id", "request_id", "grant_id", "actor"} {
		value := []byte("null")
		if raw, ok := columns[audit.ProjectionSegment(i)]; ok {
			value = raw
		}
		fmt.Fprintf(&out, `,%q:%s`, name, value)
	}
	if detail == nil {
		detail = []byte("null")
	}
	if facts == nil {
		facts = []byte("null")
	}
	fmt.Fprintf(&out, `,"detail":%s,"facts":%s}`, detail, facts)
	return out.Bytes()
}

// TestProjectionWindowsKeepLargeScalarsAndNumbers reads, through the store's native source on
// PostgreSQL, rows whose values span several 256-KiB native pieces: a string of escaped and
// multi-byte text whose piece cuts fall inside a UTF-8 sequence, an object key above 256 KiB,
// strings of exactly one piece and one byte more, a root string detail, numbers past 2^53 and of
// extreme scale, booleans, JSON null facts beside SQL NULL facts, nested arrays and a detail nested
// 10,001 deep, built and walked by the real helper. Each row is read at several FETCH, pure Window
// and caller-fill sizes, and every read equals the row built independently from what PostgreSQL
// stored (encoding/json's rendering, JSONB's key order, each number's exact lexeme) and the
// in-memory source's bytes. Every native row the relay forwards is at most 512 KiB, and a whole
// piece's row passes it.
func TestProjectionWindowsKeepLargeScalarsAndNumbers(t *testing.T) {
	h := newProjectionHarness(t)
	pattern := "snow 雪 🙂 <&> \u2028 \"q\" \\ \t\x01 é "
	big := strings.Repeat(pattern, 600<<10/len(pattern))
	for pad := 0; ; pad++ {
		padded := strings.Repeat("p", pad) + big
		if !utf8.RuneStart(padded[audit.MaxProjectionPayloadBytes]) {
			big = padded
			break
		}
	}
	hugeKey := strings.Repeat("ключ-🔑-", 300<<10/len("ключ-🔑-"))
	encode := func(s string) string {
		encoded, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	numbers := `[9007199254740993,-9007199254740993,1e300,-1.5e-300,123456789012345678901234567890.000000000000000000001,1.2300,-0,0.0,1E+2,18446744073709551616]`
	detail := `{"big":` + encode(big) + `,` + encode(hugeKey) + `:[1,"x"],"numbers":` + numbers +
		`,"flags":[true,false,null],"nested":[[[]],[[1,[2,[3]]]],{}],"empty":"","exact":` + encode(strings.Repeat("e", audit.MaxProjectionPayloadBytes)) +
		`,"plus1":` + encode(strings.Repeat("f", audit.MaxProjectionPayloadBytes+1)) + `}`
	deep := strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001)
	rows := []struct {
		name string
		row  sourceRow
	}{
		{"large scalars and numbers, JSON null facts", sourceRow{kind: "legacy.kind", actor: "broker:test", detail: detail, facts: new("null")}},
		{"a root string, SQL NULL facts", sourceRow{kind: "legacy.kind", actor: "broker:test", request: new(uuid.NewString()),
			detail: encode(strings.Repeat(pattern, 700<<10/len(pattern)) + "tail")}},
		{"kept facts", sourceRow{kind: "legacy.kind", actor: "broker:test", enrollment: new(uuid.NewString()),
			detail: `{"note":"short"}`, facts: new(`{"session":{"kind":"pod","runtime_id":` + encode(strings.Repeat(pattern, 300<<10/len(pattern))) +
				`},"lifetime_seconds":18446744073709551616,"secrets":[{"name":"A","decision":"automatic"}]}`)}},
	}
	pids := map[uint32]bool{}
	for i, fixture := range rows {
		t.Run(fixture.name, func(t *testing.T) {
			h := h.in(t)
			identity := h.insert(fixture.row)
			columns := h.storedColumns(identity.AuditID)
			if i == 0 && !bytes.Contains(columns[audit.SegmentDetail], []byte("9007199254740993")) {
				t.Fatal("PostgreSQL's stored detail lost the fixture's number past 2^53")
			}
			var facts []byte
			if raw, ok := columns[audit.SegmentFacts]; ok {
				facts = canonical(t, raw)
			}
			want := expectedRow(t, identity, columns, canonical(t, columns[audit.SegmentDetail]), facts)
			if memory := readMemory(t, identity, newMemorySource(t, columns, audit.MaxProjectionPayloadBytes, 16), audit.Redactor{}, 1<<20); !bytes.Equal(memory, want) {
				t.Fatalf("the in-memory source's row differs from the independent rendering (%d and %d bytes)", len(memory), len(want))
			}
			for _, size := range []struct{ fetch, pure, fill int }{{0, 0, 8 << 20}, {1, 64 << 10, 512 << 10}, {3, 0, 100 << 10}} {
				h.trace.reset()
				got, fills, _ := h.read(identity, audit.Redactor{}, size.fetch, size.pure, size.fill)
				if !bytes.Equal(got, want) {
					t.Fatalf("fetch %d, pure %d, fill %d: the projection (%d bytes, sha256 %x) differs from the independent rendering (%d bytes, sha256 %x)",
						size.fetch, size.pure, size.fill, len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
				}
				t.Logf("fetch %d, pure %d, fill %d: %d bytes in %d fills", size.fetch, size.pure, size.fill, len(got), len(fills))
				for _, fill := range h.trace.fills() {
					pids[fill[0].pid] = true
				}
			}
		})
	}

	t.Run("a detail nested 10,001 deep", func(t *testing.T) {
		h := h.in(t)
		identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: deep})
		columns := h.storedColumns(identity.AuditID)
		if string(columns[audit.SegmentDetail]) != deep {
			t.Fatalf("PostgreSQL stored the deep detail as %d bytes of other text", len(columns[audit.SegmentDetail]))
		}
		want := expectedRow(t, identity, columns, []byte(deep), nil)
		h.trace.reset()
		got, _, _ := h.read(identity, audit.Redactor{}, 0, 0, 64<<10)
		if !bytes.Equal(got, want) {
			t.Fatalf("the deep detail's projection (%d bytes) differs from the independent rendering (%d bytes)", len(got), len(want))
		}
		for _, fill := range h.trace.fills() {
			pids[fill[0].pid] = true
		}
	})

	largest, count := h.dataRows(pids)
	if count == 0 || largest > maxAuditProjectionRowBytes || largest <= audit.MaxProjectionPayloadBytes {
		t.Fatalf("the relay forwarded %d native rows to the fills, the largest %d bytes; want every one at most %d bytes and a whole %d-byte piece's among them",
			count, largest, maxAuditProjectionRowBytes, audit.MaxProjectionPayloadBytes)
	}
	t.Logf("the largest of %d native rows the fills received is %d bytes", count, largest)
}

var (
	fillMiddle  = regexp.MustCompile(`^(move absolute \d+ in|fetch forward \d+ from) ` + auditProjectionCursor + `$`)
	moveTarget  = regexp.MustCompile(`^move absolute (\d+) in `)
	fetchCount  = regexp.MustCompile(`^fetch forward (\d+) from `)
	selectAudit = regexp.MustCompile(`(?i)\bfrom\s+audit\b`)
)

// TestProjectionFillHasOneSelectedAuditRow reads a judged row whose long caller text makes the
// pure projection return early inside a fill (a lookahead miss past its 8 KiB) and whose calls
// array takes its descriptor prepass, in caller fills of 32 KiB. Every fill is one READ COMMITTED
// READ ONLY transaction on one backend whose statements are, as the relay's client sent them,
// BEGIN, the transaction-local 30-second idle_in_transaction_session_timeout, the one DECLARE of
// the source query, the header's FETCH ABSOLUTE 1, MOVE ABSOLUTE and FETCH FORWARD only, CLOSE and
// COMMIT; in it audit is scanned once (the transaction's own scan counters, read in it before the
// DECLARE and before the CLOSE), no transaction ID is ever assigned, and the idle timeout reads
// 30s, while the session's own, after the fill, is still the URL's 0. At least one fill spans more
// than one pure Window call. After each fill the work pool holds no connection and the backend is
// idle outside a transaction. Every native row is at most 512 KiB; the same 256-KiB piece in text
// (hex) is a DataRow over that bound, and the store's own count of a row's bytes is the relay's.
func TestProjectionFillHasOneSelectedAuditRow(t *testing.T) {
	ctx := context.Background()
	h := newProjectionHarness(t)
	long := strings.Repeat("a judged call's reason, ", 2000)
	token := "xo" + "xb-" + "fixture-token"
	detail, err := json.Marshal(map[string]any{
		"calls":  []any{map[string]any{"key": "k1", "reason": long + token}, nil},
		"model":  "model-1",
		"reason": long + token + long,
		"piece":  strings.Repeat("w", audit.MaxProjectionPayloadBytes+10),
	})
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: string(audit.KindRequestJudged), actor: "judge:model-1", request: new(uuid.NewString()), detail: string(detail)})
	columns := h.storedColumns(identity.AuditID)
	want := readMemory(t, identity, newMemorySource(t, columns, 4093, 3), audit.Redactor{}, 1<<20)
	if !bytes.Contains(want, []byte("[redacted]")) || bytes.Contains(want, []byte(token)) {
		t.Fatal("the fixture's token is not redacted in the in-memory source's row")
	}

	probes := h.probeFills(auditProjectionCursor)
	h.trace.reset()
	got, sizes, p := h.read(identity, audit.Redactor{}, 0, 0, 32<<10)
	h.trace.setStart(nil)
	if !bytes.Equal(got, want) {
		t.Fatalf("the store's projection (%d bytes) differs from the in-memory source's (%d bytes)", len(got), len(want))
	}
	fills := h.trace.fills()
	if len(fills) != p.fills || len(*probes) != p.fills || p.fills != len(sizes) {
		t.Fatalf("%d caller fills, but the trace holds %d source transactions and %d probes", p.fills, len(fills), len(*probes))
	}
	if p.windows <= p.fills {
		t.Fatalf("%d pure Window calls in %d fills; want a fill whose portal outlives an early pure return", p.windows, p.fills)
	}
	declare := "declare " + auditProjectionCursor + " scroll cursor without hold for " + auditProjectionSourceSQL
	pids := map[uint32]bool{}
	for i, fill := range fills {
		pid := fill[0].pid
		pids[pid] = true
		var lines []string
		selections := 0
		for j, statement := range fill {
			lines = append(lines, statement.sql)
			if statement.pid != pid || statement.err != nil {
				t.Errorf("fill %d: statement %d (%q) ran on backend %d with %v; want backend %d and no error", i+1, j, statement.sql, statement.pid, statement.err, pid)
			}
			selections += len(selectAudit.FindAllString(statement.sql, -1))
		}
		n := len(fill)
		valid := n >= 7 && fill[0].sql == fillBegin && fill[1].sql == boundIdleSource && fill[2].sql == declare &&
			fill[3].sql == "fetch absolute 1 from "+auditProjectionCursor && fill[n-2].sql == "close "+auditProjectionCursor && fill[n-1].sql == "commit"
		for _, statement := range fill[4:max(4, n-2)] {
			valid = valid && fillMiddle.MatchString(statement.sql)
		}
		if !valid || selections != 1 {
			t.Errorf("fill %d sent %q (%d selections of audit); want BEGIN READ ONLY, the idle bound, the one DECLARE of the source query, the header FETCH, MOVE ABSOLUTE and FETCH FORWARD, CLOSE and COMMIT", i+1, lines, selections)
		}
		probe := (*probes)[i]
		if probe.pid != pid || !probe.ended || probe.xidAtStart || probe.xidAtEnd || probe.scansAtEnd-probe.scansAtStart != 1 ||
			probe.idleAtStart != "30s" || probe.idleAtEnd != "30s" {
			t.Errorf("fill %d's probe read %+v; want backend %d, no transaction ID and an idle timeout of 30s at its DECLARE and its CLOSE, and one scan of audit between them", i+1, probe, pid)
		}
		if i == 0 {
			t.Logf("first fill's statement list (probe SELECTs excluded):\n%s", strings.Join(lines, "\n"))
			t.Logf("first fill's probe: %+v; audit scans during fill: %d", probe, probe.scansAtEnd-probe.scansAtStart)
		}
		if state := h.backendState(pid); state != "idle" {
			t.Errorf("after fill %d its backend %d is %q; want idle, outside any transaction", i+1, pid, state)
		}
	}
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	idle := work.AcquireAllIdle(ctx)
	for _, conn := range idle {
		var session string
		if err := conn.QueryRow(context.WithValue(ctx, traceProbe{}, true), `select current_setting('idle_in_transaction_session_timeout')`,
			pgx.QueryExecModeSimpleProtocol).Scan(&session); err != nil || session != "0" {
			t.Errorf("after the fills backend %d's session idle_in_transaction_session_timeout is %q, %v; want the URL's 0: the fill's 30s is its transaction's alone", conn.Conn().PgConn().PID(), session, err)
		}
		conn.Release()
	}
	if len(idle) == 0 {
		t.Error("the work pool kept no connection after the fills")
	}
	t.Logf("%d bytes in %d fills of %v bytes, %d pure Window calls", len(got), p.fills, sizes, p.windows)

	largest, count := h.dataRows(pids)
	if count == 0 || largest > maxAuditProjectionRowBytes || largest <= audit.MaxProjectionPayloadBytes {
		t.Fatalf("the relay forwarded %d native rows to the fills, the largest %d bytes; want at most %d and a whole piece's", count, largest, maxAuditProjectionRowBytes)
	}

	// The control: the same whole piece fetched in text, as hex, is a DataRow over the bound, and
	// encodedDataRowBytes, the store's count, is what the relay saw for it in either format.
	conn, err := h.st.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	piece := `select s.source_generation, s.at, s.id, p.* from audit s cross join lateral audit_projection_spans_v1(s.xact_id, s.kind,
		s.enrollment_id, s.request_id, s.grant_id, s.actor, s.detail, s.facts) p where s.id = $1 and p.piece = 0 and p.byte_offset = 0
		and octet_length(p.data) = $2`
	for _, format := range []int16{pgx.TextFormatCode, pgx.BinaryFormatCode} {
		before := len(h.relay.DataRows())
		rows, err := conn.Query(ctx, piece, pgx.QueryExecModeDescribeExec, pgx.QueryResultFormats{format}, identity.AuditID, audit.MaxProjectionPayloadBytes)
		if err != nil {
			t.Fatal(err)
		}
		var counted []int
		for rows.Next() {
			counted = append(counted, encodedDataRowBytes(rows.RawValues()))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		seen := h.relay.DataRows()[before:]
		if len(counted) != 1 || len(seen) != 1 || int64(counted[0]) != seen[0].Bytes {
			t.Fatalf("format %d: the store counts %v bytes for the piece's rows, the relay saw %+v; want one row of one length", format, counted, seen)
		}
		if over := seen[0].Bytes > maxAuditProjectionRowBytes; over != (format == pgx.TextFormatCode) {
			t.Fatalf("format %d: a whole piece's DataRow is %d bytes; want it over %d only in text", format, seen[0].Bytes, maxAuditProjectionRowBytes)
		}
		t.Logf("format %d: a whole piece's DataRow is %d bytes", format, seen[0].Bytes)
	}
}

// TestProjectionFillAnswersRereadsFromItsLastFetch reads, in one caller fill of the archive's
// 8-MiB record budget, a judged row whose calls are 2,000 objects of four short strings, 36,029
// spans, the shape of the row whose fills broke the ten-second source premise. The pure
// projection reads each of those spans through several readers in turn (the structure, the calls
// prepass, a key's policy, a scalar's match and output readers), so a fill that sends a MOVE and a
// FETCH for almost every read sends tens of thousands of statements for it. A fill that answers a
// read from the rows of its last FETCH FETCHes each segment once, 16 rows at a time, and the
// detail once more for the calls prepass: its MOVE and FETCH statements stay within those FETCHes
// and a constant, which holds the MOVE back to the calls after the prepass and the MOVE past a
// piece the prepass skips at a batch's edge. The projection equals the in-memory source's, and
// the fill's log line counts the statements the trace recorded, BEGIN through COMMIT.
func TestProjectionFillAnswersRereadsFromItsLastFetch(t *testing.T) {
	h := newProjectionHarness(t)
	calls := make([]any, 2000)
	for i := range calls {
		calls[i] = map[string]any{"key": fmt.Sprintf("KEY_%04d", i), "verdict": "deny", "error": "timeout", "reason": fmt.Sprintf("short reason %d", i)}
	}
	detail, err := json.Marshal(map[string]any{"calls": calls, "model": "model-1"})
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: string(audit.KindRequestJudged), actor: "judge:model-1", request: new(uuid.NewString()), detail: string(detail)})
	columns := h.storedColumns(identity.AuditID)
	want := readMemory(t, identity, newMemorySource(t, columns, audit.MaxProjectionPayloadBytes, 16), audit.Redactor{}, 1<<20)
	counts, _ := h.header(identity.AuditID)
	spans, bound := int64(0), int64(0)
	for _, count := range counts {
		spans += count
		bound += (count + auditProjectionFetchRows - 1) / auditProjectionFetchRows
	}
	// The calls prepass FETCHes the detail's spans once more; 16 holds the few MOVEs and the
	// FETCHes a MOVE leaves short of a batch.
	bound += (counts[audit.SegmentDetail]+auditProjectionFetchRows-1)/auditProjectionFetchRows + 16

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	h.trace.reset()
	got, sizes, p := h.read(identity, audit.Redactor{}, 0, 0, 8<<20)
	if !bytes.Equal(got, want) {
		t.Fatalf("the store's projection (%d bytes, sha256 %x) differs from the in-memory source's (%d bytes, sha256 %x)", len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
	}
	fills := h.trace.fills()
	if len(fills) != 1 || len(sizes) != 1 {
		t.Fatalf("the row took %d caller fills and the trace holds %d source transactions; want the whole row in one fill", len(sizes), len(fills))
	}
	reads, moves := int64(0), 0
	for _, statement := range fills[0] {
		if fillMiddle.MatchString(statement.sql) {
			reads++
		}
		if moveTarget.MatchString(statement.sql) {
			moves++
		}
	}
	t.Logf("%d spans, %d bytes in one fill of %d pure Window calls: %d statements, %d of them MOVE and FETCH (%d MOVE), within a bound of %d",
		spans, len(got), p.windows, len(fills[0]), reads, moves, bound)
	if reads > bound {
		t.Fatalf("the fill sent %d MOVE and FETCH statements (%d MOVE) for %d spans; want at most %d: one FETCH a 16-row batch of each segment, the calls once more for the prepass, and a constant",
			reads, moves, spans, bound)
	}
	var logged []int64
	for _, record := range records.Records() {
		if record.Message != "audit projection fill" {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "statements" {
				logged = append(logged, attr.Value.Int64())
			}
			return true
		})
	}
	if len(logged) != 1 || logged[0] != int64(len(fills[0])) {
		t.Fatalf("the fill's log lines count %v statements; want one line that counts the %d the trace recorded", logged, len(fills[0]))
	}
}

// TestProjectionContinuationUsesImmutableSources starts a row's projection with one small caller
// fill, then changes everything around the row that a live read could see: a backfill freezes
// facts for it (the row's own facts are SQL NULL, as an older broker wrote them), its request and
// enrollment change, another row of the same request is appended and its generation is sealed by
// a rotation. The later fills, each selecting the row again, finish the same bytes as a whole read
// before the changes and as a fresh read after them, and the facts stay null: archive v1 reads
// the row's own columns alone. The helper the fills run is STABLE or IMMUTABLE, runs under its
// own search path, and grants PUBLIC no EXECUTE.
func TestProjectionContinuationUsesImmutableSources(t *testing.T) {
	ctx := context.Background()
	h := newProjectionHarness(t)
	credential, enrollment, request := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, h.admin.Pool, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'claimed-service', 'devbox', $2, '{}'::jsonb, now() + interval '30 days')`, credential, uuid.NewString())
	mustExec(t, h.admin.Pool, `insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'pod-uid-1', 'ada@example.com', 'sess-1', 'tp-1', $2, now() + interval '1 hour')`, enrollment, credential)
	mustExec(t, h.admin.Pool, `insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds)
		values ($1, $2, 'ship it', 'pending', 'ada@example.com', 'v1', 3600)`, request, enrollment)
	identity := h.insert(sourceRow{kind: string(audit.KindRequestCreated), actor: "session:" + enrollment, enrollment: &enrollment, request: &request,
		detail: `{"state":"pending","secrets":["ALPHA_KEY"],"service":"verified-service","note":"` + strings.Repeat("n", 5000) + `"}`})
	before, _, _ := h.read(identity, audit.Redactor{}, 0, 0, 1<<20)

	p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity, audit.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 97)
	var got bytes.Buffer
	n, done, err := p.Window(ctx, buf)
	if err != nil || done || n != len(buf) {
		t.Fatalf("the first fill answered %d bytes, done %t, %v; want a full unfinished fill", n, done, err)
	}
	got.Write(buf[:n])

	mustExec(t, h.admin.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at) values ($1, $2, $3, $4::text::jsonb, now())`,
		uuid.UUID(identity.SourceGeneration), identity.AuditID, identity.At, `{"state":"backfilled","person":"bob@example.com"}`)
	mustExec(t, h.admin.Pool, `update requests set state = 'granted', reason = 'rewritten later', decided_by = 'someone-else' where id = $1`, request)
	mustExec(t, h.admin.Pool, `update enrollments set operator = 'bob@example.com', runtime_id = 'runtime-9' where id = $1`, enrollment)
	h.insert(sourceRow{kind: string(audit.KindRequestCreated), actor: "session:" + enrollment, request: &request, detail: `{"state":"later"}`})
	if _, err := RotateAuditGeneration(ctx, h.admin, uuid.New()); err != nil {
		t.Fatal(err)
	}

	for !done {
		n, done, err = p.Window(ctx, buf)
		if err != nil {
			t.Fatalf("a fill after the changes: %v", err)
		}
		got.Write(buf[:n])
	}
	if !bytes.Equal(got.Bytes(), before) {
		t.Fatalf("the fills after the changes finished\n%s\nwant the bytes read before them\n%s", got.Bytes(), before)
	}
	after, _, _ := h.read(identity, audit.Redactor{}, 0, 0, 1<<20)
	if !bytes.Equal(after, before) {
		t.Fatalf("a fresh read after the changes answers\n%s\nwant\n%s", after, before)
	}
	if !bytes.HasSuffix(before, []byte(`,"facts":null}`)) || bytes.Contains(before, []byte("backfilled")) {
		t.Fatalf("archive v1 projected facts other than the row's own SQL NULL: %s", before)
	}

	var volatility string
	var config []string
	var public bool
	if err := h.admin.Pool.QueryRow(ctx, `select p.provolatile::text, coalesce(p.proconfig, '{}'),
			exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE')
		from pg_proc p where p.oid = 'audit_projection_spans_v1(xid8, text, uuid, uuid, uuid, text, jsonb, jsonb)'::regprocedure`).
		Scan(&volatility, &config, &public); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := h.admin.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if volatility == "v" || len(config) != 1 || config[0] != "search_path=pg_catalog, "+schema+", pg_temp" || public {
		t.Fatalf("audit_projection_spans_v1 is volatility %q with settings %q, PUBLIC EXECUTE %t; want it not VOLATILE, pinned to pg_catalog, %s, pg_temp, and no EXECUTE for PUBLIC",
			volatility, config, public, schema)
	}
}

// projectionCorpus is the bounded corpus of package audit's projection tests, written out here:
// its redaction cases (TestWindowRedactionMatchesTheExistingContractAtEveryCut), its scalar forms
// (TestEveryProjectionScalarFormIsLossless, TestProjectionV1FieldBytesStayFrozen) and its shared
// field rules (TestProjectionUsesTheSharedFieldRules). PostgreSQL's jsonb holds no \u0000 and no
// number beyond numeric's range, so a case that has one has it removed or brought into range.
func projectionCorpus(t *testing.T) (rows []sourceRow, redactors []audit.Redactor) {
	t.Helper()
	shaped := func(parts ...string) string { return strings.Join(parts, "") }
	values := []string{"seven7b", "eight8b8", "longer-value", "abcdefghij", "efghijklmn", "11111111", "22222222", "雪🙂x", "🙂🙂"}
	redact := audit.NewRedactor(values)
	texts := []string{
		"", "snow 雪🙂 end", "seven7b/eight8b8/longer-value", "abcdefghijklmn!", "1111111122222222",
		"雪🙂x!🙂🙂!雪🙂",
		"gh" + "p_" + strings.Repeat("A", 36) + "!", "github_" + "pat_" + strings.Repeat("x", 22) + "!",
		"AK" + "IA" + strings.Repeat("Z", 16) + "!", "ya" + "29.token!", "xo" + "xd-cookie%2F=!", "xo" + "xb-a!xoxb-b!",
		shaped("-----BEGIN ", "PRIVATE KEY-----\n", "fixture\n-----END ", "PRIVATE KEY-----tail"),
		shaped("before -----BEGIN ", "RSA PRIVATE KEY-----\n", "fixture with no END"),
		"-----BEGIN " + strings.Repeat("AB ", 30) + "NOT A KEY----- tail",
		"\x01\b\f\n\r\t\"\\<>&\u2028\u2029雪🙂xoxb-token!",
		"ghp_short", "-----BEGIN PRIVATE KEY----", "abcdefghijghp_" + strings.Repeat("x", 36),
	}
	for _, text := range texts {
		encoded, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
		redactors = append(redactors, redact)
	}
	deep := strings.Repeat("[", 160) + `{"x":[]}` + strings.Repeat("]", 160)
	for _, detail := range []string{
		`{"zz":{},"b":[null,true,false,9007199254740993,-0,1.2300,1e300,-9E-300,[],{},"\b\f\n\r\t\"\\<> &\u2028\u2029雪"],"a":` + deep + `,"é":0,"aa":1}`,
		`{"z":-0,"aa":"<&雪"}`,
		`[-0,9007199254740993,1.2300e-999,true,false,null,"雪🙂"]`,
	} {
		rows = append(rows, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: detail, facts: new("null")})
		redactors = append(redactors, audit.Redactor{})
	}
	token := "xo" + "xb-fixture!"
	for _, kind := range []audit.Kind{audit.KindGrantUsed, audit.KindRequestJudged, audit.KindEnrollmentCreated, "legacy.kind"} {
		rows = append(rows, sourceRow{kind: string(kind), actor: "broker:test",
			detail: fmt.Sprintf(`{"reason":%q,"runtime_id":%q,"unknown":{"deep":%q},"calls":[{"key":%q,"reason":%q}],"command":[%q]}`, token, token, token, token, token, token),
			facts:  new(fmt.Sprintf(`{"person":%q,"reason":%q,"detail":%q,"new_field":%q,"raw":{"reason":%q}}`, token, token, token, token, token))})
		redactors = append(redactors, audit.Redactor{})
	}
	return rows, redactors
}

// TestProjectionDatabaseSourceMatchesTheMemorySource reads every row of the bounded corpus through
// the store's native source at varied FETCH batches (1, 2, 3 and 16 spans), pure Window sizes (1,
// 5, 7 bytes and the whole fill) and caller fills (17, 64 and 4096 bytes and 1 MiB), and requires
// the bytes of the in-memory source over the same stored columns, which are themselves the same
// at several native pieces, batches and windows; a redaction case also equals the existing
// contract, Redactor.Text.
func TestProjectionDatabaseSourceMatchesTheMemorySource(t *testing.T) {
	h := newProjectionHarness(t)
	rows, redactors := projectionCorpus(t)
	sizes := []struct{ fetch, pure, fill int }{{16, 0, 1 << 20}, {3, 5, 64}, {1, 0, 64}, {2, 1, 17}, {16, 7, 4096}}
	for i, row := range rows {
		identity := h.insert(row)
		columns := h.storedColumns(identity.AuditID)
		redactor := redactors[i]
		want := readMemory(t, identity, newMemorySource(t, columns, audit.MaxProjectionPayloadBytes, 16), redactor, 4096)
		for _, memory := range []struct{ piece, batch, window int }{{1, 1, 1}, {3, 2, 7}, {2, 3, 64}} {
			if got := readMemory(t, identity, newMemorySource(t, columns, memory.piece, memory.batch), redactor, memory.window); !bytes.Equal(got, want) {
				t.Fatalf("row %d: the in-memory source at piece %d, batch %d, window %d answers\n%s\nwant\n%s", i, memory.piece, memory.batch, memory.window, got, want)
			}
		}
		if row.kind == "legacy.kind" && row.facts == nil {
			var text string
			if err := json.Unmarshal([]byte(row.detail), &text); err != nil {
				t.Fatal(err)
			}
			contract, _ := json.Marshal(redactor.Text(text).String())
			if !bytes.Contains(want, append(append([]byte(`,"detail":`), contract...), `,"facts":null}`...)) {
				t.Fatalf("row %d: the in-memory source's detail differs from Redactor.Text's %s", i, contract)
			}
		}
		for _, size := range sizes {
			got, _, _ := h.read(identity, redactor, size.fetch, size.pure, size.fill)
			if !bytes.Equal(got, want) {
				t.Fatalf("row %d at fetch %d, pure %d, fill %d: the store answers\n%s\nwant the in-memory source's\n%s", i, size.fetch, size.pure, size.fill, got, want)
			}
		}
	}
}

// rewindScalar is the measured rewind fixture: "-----BEGIN " + "AKIA" + 16 × "A" + " " +
// 4,194,304 × "A " + "x", 8,388,641 bytes. Its AWS-shaped token is [11,31); the PEM candidate
// stays open to the final x, so the search reads every byte before it returns that match.
func rewindScalar() string {
	return "-----BEGIN " + "AK" + "IA" + strings.Repeat("A", 16) + " " + strings.Repeat("A ", 4_194_304) + "x"
}

// rewindExpected is the fixture row's projection built without the projection code: bytes
// [11,31) of the scalar replaced by one marker, every other byte kept, and the envelope.
func rewindExpected(t *testing.T, h *projectionHarness, identity audit.ProjectionIdentity, scalar string) []byte {
	t.Helper()
	if len(scalar) != 8_388_641 || scalar[11:31] != "AK"+"IA"+strings.Repeat("A", 16) || scalar[31] != ' ' {
		t.Fatal("the rewind fixture is not the measured one")
	}
	detail := `"` + scalar[:11] + "[redacted]" + scalar[31:] + `"`
	return expectedRow(t, identity, h.storedColumns(identity.AuditID), []byte(detail), nil)
}

// cursorAfter is where a fill's cursor stands after sql, sent from position: the header's FETCH
// ABSOLUTE 1 puts it at row 1, a MOVE ABSOLUTE at its target and a FETCH FORWARD that many rows
// on; any other statement leaves it where it was.
func cursorAfter(position int64, sql string) int64 {
	switch {
	case sql == "fetch absolute 1 from "+auditProjectionCursor:
		return 1
	case moveTarget.MatchString(sql):
		target, _ := strconv.ParseInt(moveTarget.FindStringSubmatch(sql)[1], 10, 64)
		return target
	case fetchCount.MatchString(sql):
		count, _ := strconv.ParseInt(fetchCount.FindStringSubmatch(sql)[1], 10, 64)
		return position + count
	}
	return position
}

// fillMovesBack walks one fill's statements as the cursor moves and answers whether a MOVE took
// the cursor back from where the last FETCH left it.
func fillMovesBack(fill []tracedStatement) bool {
	position := int64(0)
	for _, statement := range fill {
		next := cursorAfter(position, statement.sql)
		if moveTarget.MatchString(statement.sql) && next < position {
			return true
		}
		position = next
	}
	return false
}

// TestProjectionRewindFixtureIsReconstructedExactly reads the measured rewind fixture as its row's
// root string detail through the store, twice in caller fills of the archive's 8-MiB record
// budget and twice in 4-MiB fragment fills, and every read equals, byte for byte and by SHA-256,
// the row built independently: "-----BEGIN ", one marker for [11,31), and every later byte. A
// fill of more than 8,192 bytes (the head and tail lookahead) moves its cursor back inside itself
// at least once, and every native row is at most 512 KiB.
func TestProjectionRewindFixtureIsReconstructedExactly(t *testing.T) {
	h := newProjectionHarness(t)
	scalar := rewindScalar()
	encoded, err := json.Marshal(scalar)
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
	want := rewindExpected(t, h, identity, scalar)
	pids := map[uint32]bool{}
	movedBack := 0
	for _, fill := range []int{8 << 20, 8 << 20, 4 << 20, 4 << 20} {
		h.trace.reset()
		got, sizes, p := h.read(identity, audit.Redactor{}, 0, 0, fill)
		if !bytes.Equal(got, want) {
			t.Fatalf("fills of %d bytes: the projection is %d bytes, sha256 %x; want %d bytes, sha256 %x", fill, len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
		}
		fills := h.trace.fills()
		if len(fills) != len(sizes) {
			t.Fatalf("%d fills, but the trace holds %d source transactions", len(sizes), len(fills))
		}
		for i, statements := range fills {
			pids[statements[0].pid] = true
			if sizes[i] > 8192 && fillMovesBack(statements) {
				movedBack++
			}
		}
		t.Logf("fills of %d bytes: %v, %d pure Window calls, sha256 %x", fill, sizes, p.windows, sha256.Sum256(got))
	}
	if movedBack == 0 {
		t.Fatal("no fill of more than 8,192 bytes moved its cursor back: the rewind was not read from the fill's own portal")
	}
	largest, count := h.dataRows(pids)
	if count == 0 || largest > maxAuditProjectionRowBytes || largest <= audit.MaxProjectionPayloadBytes {
		t.Fatalf("the relay forwarded %d native rows to the fills, the largest %d bytes; want at most %d and a whole piece's", count, largest, maxAuditProjectionRowBytes)
	}
}

// TestProjectionSourceErrorFailsTheFill loses, through the wire relay, the answer to one statement
// of a fill of the rewind fixture: the header's FETCH; a FETCH in the middle of the scalar while
// the search is inside the unfinished PEM candidate; and the MOVE that takes the cursor back to
// the scalar's first piece once a search has read the whole scalar. Each fill fails with an error, publishes no byte,
// leaves no redacted end of the scalar, and fails the call after it too; the connection
// whose answer was lost is taken out of the pool. A new projection of the row then reads it whole
// and identical to the independent rendering.
func TestProjectionSourceErrorFailsTheFill(t *testing.T) {
	ctx := context.Background()
	h := newProjectionHarness(t)
	scalar := rewindScalar()
	encoded, err := json.Marshal(scalar)
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
	want := rewindExpected(t, h, identity, scalar)
	_, bases := h.header(identity.AuditID)
	detail := bases[audit.SegmentDetail]
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range []struct {
		name string
		at   func(sql string, position int64) bool
	}{
		{"the header FETCH", func(sql string, _ int64) bool { return sql == "fetch absolute 1 from "+auditProjectionCursor }},
		{"a FETCH inside the scalar during the search", func(sql string, position int64) bool {
			return fetchCount.MatchString(sql) && position+1 == detail+16
		}},
		{"the MOVE back once a search read the whole scalar", func(sql string, position int64) bool {
			return moveTarget.MatchString(sql) && cursorAfter(position, sql) == detail && position > detail+16
		}},
	} {
		t.Run(site.name, func(t *testing.T) {
			h := h.in(t)
			var cut <-chan pgrelay.Cut
			var armErr error
			position := int64(0)
			h.trace.setStart(func(_ context.Context, conn *pgx.Conn, sql string) {
				if cut == nil && armErr == nil && site.at(sql, position) {
					cut, armErr = h.relay.Arm(conn.PgConn().PID(), pgrelay.NextAnswer)
				}
				position = cursorAfter(position, sql)
			})
			defer h.trace.setStart(nil)
			p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity, audit.Redactor{})
			if err != nil {
				t.Fatal(err)
			}
			buf := bytes.Repeat([]byte{0xff}, 8<<20)
			n, done, err := p.Window(ctx, buf)
			if armErr != nil || cut == nil {
				t.Fatalf("the cut was never armed (%v): the fill sent no statement at %s", armErr, site.name)
			}
			report := testwait.Receive(t, "the relay's report of its cut", cut)
			t.Logf("the relay lost %d bytes of backend %d's answer", report.Dropped, report.PID)
			if err == nil || errors.Is(err, io.EOF) || n != 0 || done {
				t.Fatalf("the fill whose answer was lost answered %d bytes, done %t, %v; want an error and no byte", n, done, err)
			}
			if bytes.IndexFunc(buf, func(r rune) bool { return r != 0 }) >= 0 {
				t.Fatal("the failed fill left bytes in the caller's buffer")
			}
			again, againDone, againErr := p.Window(ctx, buf)
			if againErr == nil || again != 0 || againDone {
				t.Fatalf("the call after a failed fill answered %d bytes, done %t, %v; want the projection failed for good", again, againDone, againErr)
			}
			if total := work.Stat().TotalConns(); total != 0 {
				t.Fatalf("the work pool still holds %d connections after the one whose answer was lost", total)
			}
			t.Logf("the fill failed with: %v", err)
			got, _, _ := h.read(identity, audit.Redactor{}, 0, 0, 8<<20)
			if !bytes.Equal(got, want) {
				t.Fatalf("the retry read %d bytes, sha256 %x; want %d bytes, sha256 %x", len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
			}
		})
	}
}

// TestProjectionCancelRollsBackAndKeepsAConfirmedConnection cancels a fill's context while its
// header FETCH, which runs the helper over an 8-MiB scalar and a detail nested 10,001 deep, is
// active on its backend. The fill sends a native cancel request: the FETCH ends with SQLSTATE
// 57014, the fill rolls back within pgmigrate.LockTimeout of the cancellation and answers the
// context's error, and the connection, whose ROLLBACK was confirmed, goes back to the work pool
// idle outside a transaction; the next projection's fill runs on that same backend and reads the
// row whole.
func TestProjectionCancelRollsBackAndKeepsAConfirmedConnection(t *testing.T) {
	h := newProjectionHarness(t)
	scalar := rewindScalar()
	encoded, err := json.Marshal(scalar)
	if err != nil {
		t.Fatal(err)
	}
	deep := strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001)
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded), facts: &deep})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelled time.Time
	observed := make(chan error, 1)
	var pid uint32
	h.trace.setStart(func(_ context.Context, conn *pgx.Conn, sql string) {
		if sql != "fetch absolute 1 from "+auditProjectionCursor || pid != 0 {
			return
		}
		pid = conn.PgConn().PID()
		go func() {
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				var active bool
				if err := h.admin.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity
					where pid = $1 and state = 'active' and query like 'fetch absolute 1 from %')`, int64(pid)).Scan(&active); err != nil {
					observed <- err
					return
				}
				if active {
					cancelled = time.Now()
					cancel()
					observed <- nil
					return
				}
				time.Sleep(time.Millisecond)
			}
			observed <- errors.New("the header FETCH was never seen active")
		}()
	})
	p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity, audit.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8<<20)
	n, done, err := p.Window(ctx, buf)
	returned := time.Now()
	h.trace.setStart(nil)
	if pid == 0 {
		t.Fatalf("the fill never sent its header FETCH: %v", err)
	}
	if watchErr := <-observed; watchErr != nil {
		t.Fatal(watchErr)
	}
	var pgErr *pgconn.PgError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &pgErr) || pgErr.Code != "57014" || n != 0 || done {
		t.Fatalf("the cancelled fill answered %d bytes, done %t, %v; want context.Canceled and the server's cancellation, SQLSTATE 57014", n, done, err)
	}
	if took := returned.Sub(cancelled); took > pgmigrate.LockTimeout {
		t.Fatalf("the cancelled fill returned %s after the cancellation; want within pgmigrate.LockTimeout, %s", took, pgmigrate.LockTimeout)
	}
	fills := h.trace.fills()
	if last := fills[len(fills)-1]; last[len(last)-1].sql != "rollback" || last[len(last)-1].err != nil {
		t.Fatalf("the cancelled fill ended with %q (%v); want a confirmed ROLLBACK", last[len(last)-1].sql, last[len(last)-1].err)
	}
	t.Logf("the fill returned %s after the cancellation with: %v", returned.Sub(cancelled), err)
	work, err := h.st.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stat := work.Stat(); stat.TotalConns() != 1 || stat.IdleConns() != 1 {
		t.Fatalf("after the cancelled fill the work pool holds %d connections, %d idle; want its one connection kept, idle", stat.TotalConns(), stat.IdleConns())
	}
	if state := h.backendState(pid); state != "idle" {
		t.Fatalf("after the cancelled fill its backend %d is %q; want idle, outside any transaction", pid, state)
	}

	h.trace.reset()
	got, _, _ := h.read(identity, audit.Redactor{}, 0, 0, 16<<20)
	if fills := h.trace.fills(); len(fills) == 0 || fills[0][0].pid != pid {
		t.Fatalf("the next fill ran on another backend than %d, the one the confirmed ROLLBACK kept", pid)
	}
	columns := h.storedColumns(identity.AuditID)
	want := expectedRow(t, identity, columns, []byte(`"`+scalar[:11]+"[redacted]"+scalar[31:]+`"`), []byte(deep))
	if !bytes.Equal(got, want) {
		t.Fatalf("the read after the cancellation is %d bytes, sha256 %x; want %d bytes, sha256 %x", len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
	}
}

// TestProjectionFillEndsAtExactRowBoundary checks the archive's inline classification boundary:
// a buffer exactly as long as the row gets done=true with the row's last byte, not a second fill.
// A missing row fails before emitting even its identity prefix.
func TestProjectionFillEndsAtExactRowBoundary(t *testing.T) {
	h := newProjectionHarness(t)
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"x":"snow 雪🙂"}`})
	columns := h.storedColumns(identity.AuditID)
	want := readMemory(t, identity, newMemorySource(t, columns, 3, 1), audit.Redactor{}, 7)
	got, sizes, p := h.read(identity, audit.Redactor{}, 1, 5, len(want))
	if !bytes.Equal(got, want) || len(sizes) != 1 || !p.done {
		t.Fatalf("exact-length buffer: %d bytes in %v, done %t; want %d bytes in one completed fill", len(got), sizes, p.done, len(want))
	}
	missing := identity
	missing.AuditID++
	p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, missing, audit.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	buf := bytes.Repeat([]byte{0xff}, 4096)
	n, done, err := p.Window(t.Context(), buf)
	if !errors.Is(err, ErrAuditProjectionRowMissing) || n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
		t.Fatalf("missing identity: %d bytes, done %t, %v; want ErrAuditProjectionRowMissing and a cleared buffer", n, done, err)
	}
}

// TestProjectionChecksNativeHeadersAndContinuity mutates copies of the real helper's header and
// spans, not a fake source. Invalid counts, descriptor/payload metadata and ordering must fail.
// Native segment bases also take a read straight to the correct segment, and the helper keeps
// SQL NULL apart from JSON null.
func TestProjectionChecksNativeHeadersAndContinuity(t *testing.T) {
	h := newProjectionHarness(t)
	ctx := t.Context()
	encoded, err := json.Marshal(strings.Repeat("x", audit.MaxProjectionPayloadBytes+17))
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded), facts: new("null")})
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := work.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f := watchFill(ctx, conn, identity, 0)
	defer func() {
		if err := f.end(ctx, false); err != nil {
			t.Errorf("end the fixture's read-only source operation: %v", err)
		}
	}()
	if err := f.open(); err != nil {
		t.Fatal(err)
	}
	var header projectionRow
	if _, err := f.fetch("fetch absolute 1 from "+auditProjectionCursor, func(_ int, row *projectionRow) error {
		header = *row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"record kind", "span columns", "payload", "missing count", "negative count", "overflow"} {
		t.Run(field, func(t *testing.T) {
			bad := header
			switch field {
			case "record kind":
				bad.recordKind = 1
			case "span columns":
				bad.spanColumns = 1
			case "payload":
				bad.data = []byte("x")
			case "missing count":
				bad.countColumns--
			case "negative count":
				bad.counts[0] = -1
			case "overflow":
				bad.counts[1] = math.MaxInt64
			}
			if err := f.header(&bad); err == nil {
				t.Fatal("accepted the corrupted header")
			}
		})
	}
	if err := f.header(&header); err != nil {
		t.Fatal(err)
	}
	var rows [4]audit.ProjectionSpan
	count, err := f.readSpans(ctx, audit.SpanPosition{Segment: audit.SegmentDetail}, rows[:])
	if err != nil || count != len(rows) {
		t.Fatalf("real detail spans: %d, %v; want descriptor, two pieces, end", count, err)
	}
	for _, field := range []string{"sequence", "piece", "offset", "length", "early end", "missing end", "header too short", "header too long"} {
		t.Run(field, func(t *testing.T) {
			bad := rows
			count := int64(len(bad))
			switch field {
			case "sequence":
				bad[1].Sequence++
			case "piece":
				bad[2].Piece++
			case "offset":
				bad[2].Offset++
			case "length":
				bad[0].Length++
			case "early end":
				bad[1].Kind = audit.SpanEndSegment
			case "missing end":
				bad[3].Kind = audit.SpanNull
			case "header too short":
				count--
			case "header too long":
				count++
			}
			if err := checkSpanContinuity(bad[:], 0, count); err == nil {
				t.Fatal("accepted the corrupted span continuity")
			}
		})
	}
	for _, column := range []struct {
		segment audit.ProjectionSegment
		kind    audit.SpanKind
	}{{audit.SegmentEnrollmentID, audit.SpanAbsent}, {audit.SegmentFacts, audit.SpanNull}} {
		var span [1]audit.ProjectionSpan
		if n, err := f.readSpans(ctx, audit.SpanPosition{Segment: column.segment}, span[:]); err != nil || n != 1 || span[0].Kind != column.kind {
			t.Fatalf("segment %d: %d spans of kind %d, %v; want one descriptor of kind %d", column.segment, n, span[0].Kind, err, column.kind)
		}
	}
	// The independent FETCH below moves the portal where the fill's tracking cannot see, so the
	// fill forgets its tracked position first: its next read moves the portal by MOVE ABSOLUTE.
	f.position = -1
	var native projectionRow
	if _, err := f.fetch("fetch absolute "+strconv.FormatInt(f.bases[audit.SegmentDetail], 10)+" from "+auditProjectionCursor,
		func(_ int, row *projectionRow) error { native = *row; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"segment", "ordinal", "descriptor data", "piece width"} {
		bad := native
		switch field {
		case "segment":
			bad.segment++
		case "ordinal":
			bad.ordinal++
		case "descriptor data":
			bad.data = []byte("x")
		case "piece width":
			bad.pieceBytes = audit.MaxProjectionPayloadBytes + 1
		}
		if _, err := f.span(&bad, audit.SegmentDetail, 0); err == nil {
			t.Errorf("accepted corrupted native %s", field)
		}
	}
}
