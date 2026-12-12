//go:build multiprocess

package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

// The fixtures below use the observer's native DataRow columns, retained 256-byte heads,
// per-connection statement ordinals and decoded JSON log records. No source text is inspected.
func attributionIdentity(id int64, generation byte) audit.ProjectionIdentity {
	return audit.ProjectionIdentity{SourceGeneration: [16]byte{generation}, AuditID: id, At: time.Unix(1800000000, int64(generation)*1000).UTC()}
}

// attributionColumns are the native columns of a row of id of record kind: its identity and
// kind, and every other column NULL.
func attributionColumns(id audit.ProjectionIdentity, kind int16) [][]byte {
	cols := make([][]byte, resourceColumns)
	cols[resourceColumnGeneration] = slices.Clone(id.SourceGeneration[:])
	cols[resourceColumnAt] = binary.BigEndian.AppendUint64(nil, uint64(id.At.UnixMicro()-resourcePostgresEpochMicros))
	cols[resourceColumnAuditID] = binary.BigEndian.AppendUint64(nil, uint64(id.AuditID))
	cols[resourceColumnKind] = binary.BigEndian.AppendUint16(nil, uint16(kind))
	return cols
}

// attributionHeader is the kept head of id's header row, which counts two spans in each segment.
func attributionHeader(id audit.ProjectionIdentity) []byte {
	cols := attributionColumns(id, resourceHeaderRecord)
	for i := resourceColumnCounts; i < resourceColumns; i++ {
		cols[i] = binary.BigEndian.AppendUint64(nil, 2)
	}
	return pgrelay.EncodeDataRow(cols)
}

// attributionString is the columns of a span row of id's string scalar at segment and sequence:
// its piece, -1 for its descriptor, at the byte offset that piece starts, with zero descriptor
// metadata and no data.
func attributionString(id audit.ProjectionIdentity, segment int16, sequence, piece int64) [][]byte {
	cols := attributionColumns(id, resourceSpanRecord)
	cols[resourceColumnSegment] = binary.BigEndian.AppendUint16(nil, uint16(segment))
	cols[resourceColumnOrdinal] = binary.BigEndian.AppendUint64(nil, uint64(sequence+piece+1))
	cols[resourceColumnSequence] = binary.BigEndian.AppendUint64(nil, uint64(sequence))
	cols[resourceColumnPiece] = binary.BigEndian.AppendUint64(nil, uint64(piece))
	cols[resourceColumnOffset] = binary.BigEndian.AppendUint64(nil, uint64(max(piece, 0)*audit.MaxProjectionPayloadBytes))
	cols[resourceColumnSpanKind] = binary.BigEndian.AppendUint16(nil, uint16(audit.SpanString))
	cols[resourceColumnLength] = binary.BigEndian.AppendUint64(nil, 0)
	cols[resourceColumnPieceBytes] = binary.BigEndian.AppendUint32(nil, 0)
	cols[resourceColumnBoolean] = []byte{0}
	return cols
}

// attributionDescriptor is the kept head of the descriptor of id's string scalar at segment and
// sequence, length bytes long in pieces of audit.MaxProjectionPayloadBytes.
func attributionDescriptor(id audit.ProjectionIdentity, segment int16, sequence, length int64) []byte {
	cols := attributionString(id, segment, sequence, -1)
	cols[resourceColumnLength] = binary.BigEndian.AppendUint64(nil, uint64(length))
	cols[resourceColumnPieceBytes] = binary.BigEndian.AppendUint32(nil, audit.MaxProjectionPayloadBytes)
	return pgrelay.EncodeDataRow(cols)
}

// attributionPayload is the kept head of piece of that scalar: the first 256 bytes of its row, as
// the relay keeps them, whose data column's length word counts the piece's whole width.
func attributionPayload(id audit.ProjectionIdentity, segment int16, sequence, length, piece int64) []byte {
	cols := attributionString(id, segment, sequence, piece)
	width := min(audit.MaxProjectionPayloadBytes, length-piece*audit.MaxProjectionPayloadBytes)
	cols[resourceColumnData] = make([]byte, min(128, width))
	head := pgrelay.EncodeDataRow(cols)
	dataLengthAt := 2
	for _, col := range cols[:resourceColumnData] {
		dataLengthAt += 4 + len(col)
	}
	// Keep exactly the prefix the relay retains, without allocating the uncaptured payload.
	binary.BigEndian.PutUint32(head[dataLengthAt:], uint32(width))
	return head[:min(len(head), 256)]
}

// attributionSource is a source transaction a fixture built, with a handle on each statement and
// head a case changes, so that a change lands where the case names, whatever their order.
type attributionSource struct {
	pgrelay.Transaction
	// declare is the DECLARE, closing the portal's CLOSE and commit the COMMIT that ends the
	// transaction; sent are the statements between the DECLARE and the CLOSE, in their order.
	declare, closing, commit *pgrelay.Statement
	sent                     []*pgrelay.Statement
	// A per-row fill's builder names its statements: header is the FETCH of the row's header,
	// scalar the FETCH of its scalar's descriptor and first pieces, replayMove and replay the MOVE
	// ABSOLUTE back and the FETCH that answers a piece again; descriptor and replayed are those
	// two heads. Each is nil where the builder sent none.
	header, scalar, replayMove, replay *pgrelay.Statement
	descriptor, replayed               []byte
}

func attributionTx(read uint64, fill, conn, ordinal int, kind string, sent ...pgrelay.Statement) attributionSource {
	cursor, scroll := auditFillCursor, "scroll"
	if kind == "run" {
		cursor, scroll = auditRunCursor, "no scroll"
	}
	declare := fmt.Sprintf("declare %s %s cursor without hold for WITH selected AS MATERIALIZED (SELECT a.id FROM audit AS a) SELECT * FROM selected /* audit_projection_read %d %d */", cursor, scroll, read, fill)
	statements := []pgrelay.Statement{{SQL: runSQLBegin}, {SQL: runSQLIdle}, {SQL: declare}}
	statements = append(statements, sent...)
	statements = append(statements, pgrelay.Statement{SQL: "close " + cursor}, pgrelay.Statement{SQL: "commit"})
	at := time.Unix(1800000000, 0)
	for i := range statements {
		s := &statements[i]
		s.Conn, s.PID, s.Ordinal = conn, uint32(conn+100), ordinal+i
		s.Start, s.End, s.Ready, s.Status = at, at.Add(time.Millisecond), at.Add(2*time.Millisecond), 'T'
		for _, h := range s.Heads {
			_, widths := projectionPrefixColumns(h)
			size := int64(7 + resourceColumns*4)
			for _, width := range widths {
				size += int64(max(width, 0))
			}
			s.MaxRow = max(s.MaxRow, size)
		}
	}
	statements[len(statements)-1].Status = 'I'
	source := attributionSource{
		Transaction: pgrelay.Transaction{Conn: conn, PID: uint32(conn + 100), Begin: at, End: at.Add(time.Second), Statements: statements},
		declare:     &statements[2],
		closing:     &statements[len(statements)-2],
		commit:      &statements[len(statements)-1],
	}
	for i := range sent {
		source.sent = append(source.sent, &statements[3+i])
	}
	return source
}

// attributionTxs are the relay's transactions of sources, in order.
func attributionTxs(sources ...attributionSource) []pgrelay.Transaction {
	txs := make([]pgrelay.Transaction, 0, len(sources))
	for _, s := range sources {
		txs = append(txs, s.Transaction)
	}
	return txs
}

func attributionFetch(sql string, heads ...[]byte) pgrelay.Statement {
	return pgrelay.Statement{SQL: sql, Rows: len(heads), Heads: heads}
}

// attributionSwap puts with in the place of head among the heads s answered, and counts its rows
// again. With nothing, s answers head no more.
func attributionSwap(s *pgrelay.Statement, head []byte, with ...[]byte) {
	at := slices.IndexFunc(s.Heads, func(h []byte) bool { return &h[0] == &head[0] })
	s.Heads = slices.Replace(s.Heads, at, at+1, with...)
	s.Rows = len(s.Heads)
}

func attributionFill(id audit.ProjectionIdentity, read uint64, fill int, tx attributionSource, run uint64, windows int, done, success bool) map[string]any {
	row := resourceIdentity(id)
	message := "audit projection fill"
	if run != 0 {
		message = "audit projection run fill"
	}
	bytes := 31
	if !success {
		bytes = 0
	}
	return map[string]any{"message": message, "generation": row.Generation, "at": row.At, "audit_id": id.AuditID, "read": read, "fill": fill, "backend_pid": tx.PID, "window_calls": windows, "statements": len(tx.Statements), "bytes": bytes, "done": done, "success": success, "run": run}
}

func attributionLog(lines ...map[string]any) string {
	var b strings.Builder
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			panic(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.String()
}

// attributionSingle is a per-row fill that answers id's header, then its scalar's descriptor and
// piece 0 in one FETCH.
func attributionSingle(id audit.ProjectionIdentity, read uint64, fill, ordinal int) attributionSource {
	descriptor := attributionDescriptor(id, 6, 2, resourceMeasuredScalarBytes)
	s := attributionTx(read, fill, 3, ordinal, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHeader(id)),
		attributionFetch("fetch forward 16 from "+auditFillCursor, descriptor, attributionPayload(id, 6, 2, resourceMeasuredScalarBytes, 0)))
	s.header, s.scalar, s.descriptor = s.sent[0], s.sent[1], descriptor
	return s
}

func TestResourceAttributionMixedRowsAndRepeatedReads(t *testing.T) {
	t.Parallel()
	a, b := attributionIdentity(7, 1), attributionIdentity(7, 2)
	first, other, repeat := attributionSingle(a, 11, 1, 0), attributionSingle(b, 12, 1, 20), attributionSingle(a, 13, 1, 40)
	log := attributionLog(attributionFill(b, 12, 1, other, 0, 3, true, true), attributionFill(a, 13, 1, repeat, 0, 4, true, true), attributionFill(a, 11, 1, first, 0, 2, true, true))
	got := resourceFillObservations(log, attributionTxs(repeat, first, other))
	if status, _ := got.selectionStatus(); status != auditPass || len(got.Reads) != 3 || len(got.Fills) != 3 {
		t.Fatalf("mixed/repeated reads: %+v", got)
	}
	for i, want := range []struct {
		row              resourceRowIdentity
		read             uint64
		windows, ordinal int
	}{{resourceIdentity(a), 11, 2, 2}, {resourceIdentity(b), 12, 3, 22}, {resourceIdentity(a), 13, 4, 42}} {
		r, f := got.Reads[i], got.Fills[i]
		if r.Row != want.row || r.Read != want.read || r.CallerFills != 1 || r.Windows != want.windows || !r.Complete || f.Native == nil || f.Native.DeclareOrdinal != want.ordinal {
			t.Errorf("read %d got %+v / %+v, want %+v", i, r, f, want)
		}
	}
	// A failed attempt and its later complete retry remain different reads of the same row.
	first.commit.SQL = "rollback"
	failed := attributionFill(a, 11, 1, first, 0, 2, false, false)
	retry := resourceFillObservations(attributionLog(failed, attributionFill(a, 13, 1, repeat, 0, 4, true, true)), attributionTxs(first, repeat))
	if len(retry.Problems) != 0 || len(retry.Reads) != 2 || !retry.Reads[0].Failed || retry.Reads[0].Complete || !retry.Reads[1].Complete || retry.Reads[0].Read == retry.Reads[1].Read {
		t.Fatalf("failed attempt and retry lost their identities: %+v", retry)
	}
}

func TestResourceAttributionRejectsMissingAmbiguousAndForeignJoins(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	const (
		label    = "source DECLARE has a missing, malformed or conflicting read/fill identity"
		columns  = "caller fill has missing, invalid or repeated join columns"
		disagree = "caller fill disagrees with native row, backend, membership or statement count"
	)
	// joinCase is what a case changes: the fill's transaction and its caller fill's log line, the
	// relay's other transactions, and the log's lines, which hold that line.
	type joinCase struct {
		tx     attributionSource
		line   map[string]any
		others []attributionSource
		lines  []map[string]any
	}
	// Each case breaks one join, and names the selection status and the problem that break causes.
	for _, c := range []struct {
		name    string
		mutate  func(f *joinCase)
		status  auditStatus
		problem string
	}{
		{"missing label", func(f *joinCase) { f.tx.declare.SQL = strings.Split(f.tx.declare.SQL, " /*")[0] }, auditUnknown, label},
		{"malformed label", func(f *joinCase) { f.tx.declare.SQL = strings.Replace(f.tx.declare.SQL, "read 11", "read 011", 1) }, auditUnknown, label},
		{"duplicate label suffix", func(f *joinCase) { f.tx.declare.SQL += " /* audit_projection_read 11 1 */" }, auditUnknown, label},
		{"missing log", func(f *joinCase) { f.lines = nil }, auditUnknown, "source operation lacks a complete log/native join or confirmed end"},
		{"duplicate log", func(f *joinCase) { f.lines = append(f.lines, f.line) }, auditUnknown, columns},
		{"duplicate native operation", func(f *joinCase) { f.others = append(f.others, attributionSingle(id, 11, 1, 20)) }, auditFail, "caller fill has no unique native operation"},
		{"missing native header", func(f *joinCase) { f.tx.header.Heads = nil }, auditUnknown, "native FETCH lacks retained identity headers"},
		{"foreign generation", func(f *joinCase) { f.line["generation"] = resourceIdentity(attributionIdentity(7, 2)).Generation }, auditUnknown, disagree},
		{"foreign time", func(f *joinCase) { f.line["at"] = id.At.Add(time.Microsecond).Format(time.RFC3339Nano) }, auditUnknown, disagree},
		{"wrong backend", func(f *joinCase) { f.line["backend_pid"] = f.tx.PID + 1 }, auditUnknown, disagree},
		{"missing window count", func(f *joinCase) { delete(f.line, "window_calls") }, auditUnknown, columns},
		{"fill gap", func(f *joinCase) { f.line["fill"] = 2 }, auditUnknown, "read has mixed rows, a fill gap, or fills after completion/failure"},
		{"mixed rows in one transaction", func(f *joinCase) {
			attributionSwap(f.tx.scalar, f.tx.descriptor, attributionPayload(attributionIdentity(8, 1), 6, 2, resourceMeasuredScalarBytes, 0))
		}, auditUnknown, disagree},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := joinCase{tx: attributionSingle(id, 11, 1, 0)}
			f.line = attributionFill(id, 11, 1, f.tx, 0, 2, true, true)
			f.lines = []map[string]any{f.line}
			c.mutate(&f)
			got := resourceFillObservations(attributionLog(f.lines...), attributionTxs(append([]attributionSource{f.tx}, f.others...)...))
			if status, _ := got.selectionStatus(); status != c.status || !slices.Contains(got.Problems, c.problem) {
				t.Fatalf("%s: status %s with problems %q, want %s with %q: %+v", c.name, status, got.Problems, c.status, c.problem, got)
			}
		})
	}
}

func TestResourceAttributionSharedRunAndFallbackCosts(t *testing.T) {
	t.Parallel()
	a, b, c := attributionIdentity(7, 1), attributionIdentity(8, 1), attributionIdentity(9, 1)
	run := attributionTx(20, 0, 4, 10, "run", attributionFetch(runSQLFetch, attributionHeader(a), attributionHeader(b)))
	fallback := attributionSingle(b, 23, 1, 50)
	log := attributionLog(map[string]any{"message": "audit projection run", "read": 20, "backend_pid": run.PID, "selected_rows": []audit.ProjectionIdentity{a, b, c}}, attributionFill(a, 21, 1, run, 20, 2, true, true), attributionFill(b, 22, 1, run, 20, 0, false, false), attributionFill(b, 23, 1, fallback, 0, 3, true, true))
	got := resourceFillObservations(log, attributionTxs(run, fallback))
	if len(got.Problems) != 0 || len(got.Sources[0].Selected) != 3 || len(got.Sources[0].Fetched) != 2 || len(got.Reads) != 3 {
		t.Fatalf("shared source/fallback lost actual membership: %+v", got)
	}
	ops := []backendOperation{
		{PID: run.PID, Conn: run.Conn, DeclareOrdinal: 12, CloseOrdinal: 14, Serial: 1, TemporaryBytes: 100, MemoryContexts: 300, BaselineRSS: 10, VmHWM: 40, AnonPeak: 20, SharedPeak: 5},
		{PID: fallback.PID, Conn: fallback.Conn, DeclareOrdinal: 52, CloseOrdinal: 55, Serial: 2, TemporaryBytes: 17, MemoryContexts: 50, BaselineRSS: 10, VmHWM: 35, AnonPeak: 15, SharedPeak: 3},
	}
	joined, rows, err := resourceBackendAttribution(ops, got, resourceBackendBoundary(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || joined[0].Read != 20 || joined[1].Read != 23 || len(joined[0].Rows) != 3 || ops[0].Read != 0 {
		t.Fatalf("backend joins/caller records changed: %+v / %+v", joined, rows)
	}
	for _, want := range []struct {
		row            resourceRowIdentity
		temp, contexts int64
		serials        []int
	}{{resourceIdentity(a), 100, 300, []int{1}}, {resourceIdentity(b), 117, 350, []int{1, 2}}, {resourceIdentity(c), 100, 300, []int{1}}} {
		i := slices.IndexFunc(rows, func(r resourceBackendRow) bool { return r.Row == want.row })
		if i < 0 {
			t.Fatalf("missing selected row %+v", want.row)
		}
		r := rows[i]
		if r.Attribution != "SHARED" || r.TemporaryBytes != want.temp || r.MemoryContexts != want.contexts || !slices.Equal(r.Operations, want.serials) || !slices.Equal(r.Shared, []int{1}) || r.MaxRSSDelta != 30 {
			t.Errorf("row cost %+v, want full shared cost and %+v", r, want)
		}
	}
	bad := slices.Clone(ops)
	bad[0].Conn++
	if _, rows, err := resourceBackendAttribution(bad, got, resourceBackendBoundary(nil)); err == nil || len(rows) != 0 {
		t.Fatalf("missing backend/native association yielded costs: %+v, %v", rows, err)
	}
	ambiguous := got
	ambiguous.Sources = append(slices.Clone(got.Sources), got.Sources[0])
	if _, rows, err := resourceBackendAttribution(ops, ambiguous, resourceBackendBoundary(nil)); err == nil || len(rows) != 0 {
		t.Fatalf("ambiguous backend/native association yielded costs: %+v, %v", rows, err)
	}
}

func TestResourceAttributionScalarRewindIsolation(t *testing.T) {
	t.Parallel()
	measured, foreign := attributionIdentity(7, 1), attributionIdentity(8, 1)
	row := resourceIdentity(measured)
	// transaction is a per-row fill of id's string scalar at segment 6 and sequence 2: its header,
	// a MOVE ABSOLUTE forward, then its descriptor and piece 0, or pieces 0 through 4 where high;
	// on a replay, a MOVE ABSOLUTE back to the descriptor's row and a FETCH of piece 0 again.
	transaction := func(id audit.ProjectionIdentity, read uint64, fill, ordinal int, length int64, replay, high bool) attributionSource {
		heads := [][]byte{attributionDescriptor(id, 6, 2, length)}
		last := int64(0)
		if high {
			last = 4
		}
		for i := int64(0); i <= last; i++ {
			heads = append(heads, attributionPayload(id, 6, 2, length, i))
		}
		sent := []pgrelay.Statement{attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHeader(id)), {SQL: "move absolute 15 in " + auditFillCursor}, attributionFetch("fetch forward 16 from "+auditFillCursor, heads...)}
		var replayed []byte
		if replay {
			replayed = attributionPayload(id, 6, 2, length, 0)
			sent = append(sent, pgrelay.Statement{SQL: "move absolute 16 in " + auditFillCursor}, attributionFetch("fetch forward 16 from "+auditFillCursor, replayed))
		}
		f := attributionTx(read, fill, 3, ordinal, "fill", sent...)
		f.header, f.scalar, f.descriptor = f.sent[0], f.sent[2], heads[0]
		if replay {
			f.replayMove, f.replay, f.replayed = f.sent[3], f.sent[4], replayed
		}
		return f
	}
	large := transaction(foreign, 30, 1, 0, 160<<20, true, true)
	first := transaction(measured, 31, 1, 20, resourceMeasuredScalarBytes, false, true)
	repeat := transaction(measured, 32, 1, 40, resourceMeasuredScalarBytes, false, false)
	log := attributionLog(attributionFill(foreign, 30, 1, large, 0, 2, true, true), attributionFill(measured, 31, 1, first, 0, 2, true, true), attributionFill(measured, 32, 1, repeat, 0, 2, true, true))
	joined := resourceFillObservations(log, attributionTxs(large, first, repeat))
	got, known := resourceObservedRewind(row, joined)
	if !known || got.MaxBackward != 0 {
		t.Fatalf("foreign large scalar/repeated read supplied rewind: %+v, joined=%+v", got, joined)
	}
	// Nor can two caller fills of one complete read supply a same-fill rewind.
	secondFill := transaction(measured, 31, 2, 40, resourceMeasuredScalarBytes, false, false)
	// A real continuation can fetch only payloads; its descriptor belongs to this read.
	attributionSwap(secondFill.scalar, secondFill.descriptor)
	joined = resourceFillObservations(attributionLog(attributionFill(measured, 31, 1, first, 0, 2, false, true), attributionFill(measured, 31, 2, secondFill, 0, 2, true, true)), attributionTxs(first, secondFill))
	if got, known = resourceObservedRewind(row, joined); !known || got.MaxBackward != 0 {
		t.Fatalf("separate fills supplied rewind: %+v, %+v", got, joined)
	}
	positive := transaction(measured, 33, 1, 60, resourceMeasuredScalarBytes, true, true)
	joined = resourceFillObservations(attributionLog(attributionFill(measured, 33, 1, positive, 0, 3, true, true)), attributionTxs(positive))
	got, known = resourceObservedRewind(row, joined)
	if !known || got.MaxBackward != 5*audit.MaxProjectionPayloadBytes || got.Read != 33 || got.Fill != 1 || got.Segment != 6 || got.Sequence != 2 || got.MoveOrdinal != 66 || got.FetchOrdinal != 67 || got.Native.DeclareOrdinal != 62 || got.FromOffset != 5*audit.MaxProjectionPayloadBytes || got.ToOffset != 0 || got.FromOrdinal != 21 || got.ToOrdinal != 17 {
		t.Fatalf("same-fill scalar witness lost its exact coordinates: %+v / %+v", got, joined)
	}
	// rewindCase is what a case changes: the positive fill above, the relay's other transactions
	// and the log's lines, which hold the fill's caller fill.
	type rewindCase struct {
		fill   attributionSource
		others []attributionSource
		lines  []map[string]any
	}
	// Each case changes one thing of the positive fill. It names the attribution problem that
	// change causes, "" for none; whether the rewind stays known; and the native rows the fill's
	// MOVEs traverse, which the observation keeps beside a zero rewind, 0 where no fill joins.
	for _, c := range []struct {
		name      string
		mutate    func(f *rewindCase)
		problem   string
		known     bool
		traversed int64
	}{
		{"segment", func(f *rewindCase) {
			attributionSwap(f.fill.replay, f.fill.replayed,
				attributionDescriptor(measured, 7, 2, resourceMeasuredScalarBytes), attributionPayload(measured, 7, 2, resourceMeasuredScalarBytes, 0))
		}, "", true, 19},
		{"sequence", func(f *rewindCase) {
			attributionSwap(f.fill.replay, f.fill.replayed,
				attributionDescriptor(measured, 6, 3, resourceMeasuredScalarBytes), attributionPayload(measured, 6, 3, resourceMeasuredScalarBytes, 0))
		}, "", true, 19},
		// The whole other scalar, descriptor included, has the wrong decoded length.
		{"scalar length", func(f *rewindCase) { f.fill = transaction(measured, 33, 1, 60, 160<<20, true, true) }, "", true, 19},
		{"scalar kind", func(f *rewindCase) {
			for _, s := range []*pgrelay.Statement{f.fill.scalar, f.fill.replay} {
				for _, head := range s.Heads {
					cols, _ := projectionPrefixColumns(head)
					binary.BigEndian.PutUint16(cols[resourceColumnSpanKind], uint16(audit.SpanNumber))
				}
			}
		}, "", true, 19},
		{"no backward MOVE", func(f *rewindCase) { f.fill.replayMove.SQL = "move absolute 30 in " + auditFillCursor }, "", true, 23},
		{"missing join", func(f *rewindCase) { f.lines = nil }, "source operation lacks a complete log/native join or confirmed end", false, 0},
		{"missing descriptor", func(f *rewindCase) { attributionSwap(f.fill.scalar, f.fill.descriptor) }, "", false, 18},
		{"descriptor from another read", func(f *rewindCase) {
			attributionSwap(f.fill.scalar, f.fill.descriptor)
			other := attributionSingle(measured, 34, 1, 80)
			f.others = append(f.others, other)
			f.lines = append(f.lines, attributionFill(measured, 34, 1, other, 0, 1, true, true))
		}, "", false, 18},
		{"conflicting descriptor", func(f *rewindCase) {
			f.fill.replay.Heads = append(f.fill.replay.Heads, attributionDescriptor(measured, 6, 2, resourceMeasuredScalarBytes+1))
			f.fill.replay.Rows = len(f.fill.replay.Heads)
		}, "", false, 19},
		{"descriptor ordinal", func(f *rewindCase) {
			cols, _ := projectionPrefixColumns(f.fill.descriptor)
			binary.BigEndian.PutUint64(cols[resourceColumnOrdinal], 3)
		}, "", false, 19},
		{"payload offset", func(f *rewindCase) {
			cols, _ := projectionPrefixColumns(f.fill.replayed)
			binary.BigEndian.PutUint64(cols[resourceColumnOffset], 1)
		}, "", false, 19},
		{"payload descriptor metadata", func(f *rewindCase) {
			cols, _ := projectionPrefixColumns(f.fill.replayed)
			binary.BigEndian.PutUint64(cols[resourceColumnLength], uint64(resourceMeasuredScalarBytes))
			binary.BigEndian.PutUint32(cols[resourceColumnPieceBytes], audit.MaxProjectionPayloadBytes)
		}, "", false, 19},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := rewindCase{fill: transaction(measured, 33, 1, 60, resourceMeasuredScalarBytes, true, true)}
			f.lines = []map[string]any{attributionFill(measured, 33, 1, f.fill, 0, 3, true, true)}
			c.mutate(&f)
			a := resourceFillObservations(attributionLog(f.lines...), attributionTxs(append([]attributionSource{f.fill}, f.others...)...))
			if c.problem == "" && len(a.Problems) != 0 || c.problem != "" && !slices.Contains(a.Problems, c.problem) {
				t.Fatalf("%s: attribution problems %q, want %q (none where empty)", c.name, a.Problems, c.problem)
			}
			want := resourceRewindObservation{Row: row, ScalarBytes: resourceMeasuredScalarBytes}
			if c.traversed != 0 {
				want.resourceFillKey, want.Native, want.Traversed, want.FirstFetchNS = resourceFillKey{Read: 33, Fill: 1}, a.Sources[0].Native, c.traversed, time.Millisecond.Nanoseconds()
			}
			if w, known := resourceObservedRewind(row, a); known != c.known || w != want {
				t.Errorf("%s: rewind %+v, known=%t; want %+v, known=%t", c.name, w, known, want, c.known)
			}
		})
	}
}

func TestResourceAttributionRunIdentityIsolation(t *testing.T) {
	t.Parallel()
	target, foreign := attributionIdentity(7, 1), attributionIdentity(7, 2)
	tail := attributionIdentity(8, 2)
	run := attributionTx(40, 0, 4, 0, "run",
		attributionFetch(runSQLFetch, attributionHeader(foreign)),
		attributionFetch(runSQLFetch, attributionHeader(tail)))
	if served, open := resourceRunServedOpen(attributionTxs(run), target); served || open {
		t.Fatalf("another generation with the same audit id served target: served=%t open=%t", served, open)
	}
	if served, open := resourceRunServedOpen(attributionTxs(run), foreign); !served || !open {
		t.Fatalf("actual run member lost its open-run witness: served=%t open=%t", served, open)
	}
	fill := attributionSingle(target, 41, 1, 20)
	foreignFill := attributionFill(foreign, 42, 1, fill, 0, 1, true, true)
	targetFill := attributionFill(target, 41, 1, fill, 0, 1, true, true)
	foreignLeft := attributionFill(foreign, 43, 1, run, 40, 0, false, false)
	foreignLeft["left"] = true
	log := attributionLog(foreignFill, targetFill, foreignLeft)
	if fills, left := resourceRowPerRowServed(log, target); fills != 1 || left {
		t.Fatalf("foreign row leaked into target counts: fills=%d left=%t", fills, left)
	}
	if fills, left := resourceRowPerRowServed(log, foreign); fills != 1 || !left {
		t.Fatalf("actual foreign row lost its counts: fills=%d left=%t", fills, left)
	}
	later := target
	later.At = later.At.Add(time.Microsecond)
	if fills, left := resourceRowPerRowServed(log, later); fills != 0 || left {
		t.Fatalf("another time with the same generation/id borrowed counts: %d %t", fills, left)
	}
	if served, open := resourceRunServedOpen(attributionTxs(run), later); served || open {
		t.Fatalf("another time borrowed run membership: %t %t", served, open)
	}
}

func TestResourceAttributionBackendLogWindows(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	first, second := attributionSingle(id, 51, 1, 0), attributionSingle(id, 52, 1, 20)
	at := first.Begin
	first.End, second.End = at.Add(3*time.Millisecond), at.Add(9*time.Millisecond)
	a := resourceFillObservations(attributionLog(attributionFill(id, 51, 1, first, 0, 1, true, true), attributionFill(id, 52, 1, second, 0, 1, true, true)), attributionTxs(first, second))
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	ops := []backendOperation{
		{Serial: 1, Conn: first.Conn, PID: first.PID, DeclareOrdinal: 2, CloseOrdinal: 5, Begin: at.Add(100 * time.Microsecond)},
		{Serial: 2, Conn: second.Conn, PID: second.PID, DeclareOrdinal: 22, CloseOrdinal: 25, Begin: at.Add(5 * time.Millisecond)},
	}
	logs := []auditPGLog{
		{PID: first.PID, At: at, Kind: "temp", Bytes: 11},
		{PID: first.PID, At: at.Add(time.Millisecond), Kind: "memory-contexts", Bytes: 100},
		{PID: second.PID, At: at.Add(5 * time.Millisecond), Kind: "temp", Bytes: 17},
		{PID: second.PID, At: at.Add(6 * time.Millisecond), Kind: "memory-contexts", Bytes: 200},
		{PID: 999, At: at, Kind: "temp", Bytes: 10000},
	}
	observed := slices.Clone(ops)
	if err := resourceBackendLogCosts(observed, a.Sources, resourceBackendBoundary(nil), logs); err != nil {
		t.Fatal(err)
	}
	if observed[0].TemporaryBytes != 11 || observed[0].MemoryContexts != 100 || observed[1].TemporaryBytes != 17 || observed[1].MemoryContexts != 200 {
		t.Fatalf("resource logs lost their exact operation windows: %+v", observed)
	}
	// Coarse timestamps can overlap two real operations. Neither receives an invented split.
	ambiguous := slices.Clone(a.Sources)
	ambiguous[0].End = at.Add(6 * time.Millisecond)
	observed = slices.Clone(ops)
	err := resourceBackendLogCosts(observed, ambiguous, resourceBackendBoundary(nil), []auditPGLog{{PID: first.PID, At: at.Add(5 * time.Millisecond), Kind: "temp", Bytes: 31}})
	if err == nil || !strings.Contains(err.Error(), "2 operation candidates") || observed[0].TemporaryBytes != 0 || observed[1].TemporaryBytes != 0 {
		t.Fatalf("ambiguous resource log was attributed: %+v / %v", observed, err)
	}
	err = resourceBackendLogCosts(slices.Clone(ops), a.Sources, resourceBackendBoundary(nil), []auditPGLog{{PID: first.PID, At: at.Add(4 * time.Millisecond), Kind: "temp", Bytes: 31}})
	if err == nil || !strings.Contains(err.Error(), "0 operation candidates") {
		t.Fatalf("out-of-operation resource cost was silently zeroed: %v", err)
	}
}

func TestResourceAttributionRunMembershipMissingOrAmbiguous(t *testing.T) {
	t.Parallel()
	a, b := attributionIdentity(7, 1), attributionIdentity(8, 1)
	// Each case logs the run's membership line as mutate returns it, beside the run's caller fill,
	// and names the problem that causes.
	for _, c := range []struct {
		name    string
		mutate  func(membership map[string]any) []map[string]any
		problem string
	}{
		{"missing membership", func(map[string]any) []map[string]any { return nil }, "source operation lacks a complete log/native join or confirmed end"},
		{"duplicate membership", func(m map[string]any) []map[string]any { return []map[string]any{m, m} }, "run membership conflicts with its native operation"},
		{"missing row time", func(m map[string]any) []map[string]any {
			m["selected_rows"] = []map[string]any{{"SourceGeneration": a.SourceGeneration, "AuditID": a.AuditID}}
			return []map[string]any{m}
		}, "run membership lacks a complete row identity"},
		{"foreign membership", func(m map[string]any) []map[string]any {
			m["selected_rows"] = []audit.ProjectionIdentity{attributionIdentity(7, 2), b}
			return []map[string]any{m}
		}, "run FETCH answered a row outside its explicit membership"},
		{"repeated member", func(m map[string]any) []map[string]any {
			m["selected_rows"] = []audit.ProjectionIdentity{a, a}
			return []map[string]any{m}
		}, "run membership contains an invalid or repeated row identity"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := attributionTx(60, 0, 4, 0, "run", attributionFetch(runSQLFetch, attributionHeader(a)))
			membership := map[string]any{"message": "audit projection run", "read": 60, "backend_pid": run.PID, "selected_rows": []audit.ProjectionIdentity{a, b}}
			lines := append(c.mutate(membership), attributionFill(a, 61, 1, run, 60, 2, true, true))
			got := resourceFillObservations(attributionLog(lines...), attributionTxs(run))
			status, _ := got.selectionStatus()
			if status != auditUnknown || !slices.Contains(got.Problems, c.problem) || len(got.Sources) != 1 {
				t.Fatalf("%s borrowed a native association: status %s with problems %q, want %q: %+v", c.name, status, got.Problems, c.problem, got)
			}
			op := backendOperation{Serial: 1, PID: run.PID, Conn: run.Conn, DeclareOrdinal: run.declare.Ordinal, CloseOrdinal: run.closing.Ordinal, TemporaryBytes: 100}
			if _, costs, err := resourceBackendAttribution([]backendOperation{op}, got, resourceBackendBoundary(nil)); err == nil || len(costs) != 0 {
				t.Fatalf("%s fabricated row costs: %+v / %v", c.name, costs, err)
			}
		})
	}
}

func TestResourceAttributionCompleteRowCostsAcrossRetries(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	failed, first, last := attributionSingle(id, 70, 1, 0), attributionSingle(id, 71, 1, 20), attributionSingle(id, 71, 2, 40)
	failed.commit.SQL = "rollback"
	failed.closing.Code = "57014"
	failed.closing.Status = 'E'
	sources := []attributionSource{failed, first, last}
	log := attributionLog(attributionFill(id, 71, 2, last, 0, 4, true, true), attributionFill(id, 70, 1, failed, 0, 2, false, false), attributionFill(id, 71, 1, first, 0, 3, false, true))
	a := resourceFillObservations(log, attributionTxs(sources...))
	if len(a.Problems) != 0 || len(a.Reads) != 2 || !a.Reads[0].Failed || !a.Reads[1].Complete || a.Reads[1].CallerFills != 2 || a.Reads[1].Windows != 7 {
		t.Fatalf("retry/complete read lost its fills: %+v", a)
	}
	if a.Sources[0].Native.CloseOrdinal != 5 || a.Sources[0].Native.EndOrdinal != 6 {
		t.Fatalf("failed CLOSE must end the resource observation before its later ROLLBACK: %+v", a.Sources[0].Native)
	}
	var operations []backendOperation
	for i, s := range sources {
		operations = append(operations, backendOperation{Serial: i + 1, PID: s.PID, Conn: s.Conn, DeclareOrdinal: s.declare.Ordinal, CloseOrdinal: s.closing.Ordinal, TemporaryBytes: int64(3 + 2*i), MemoryContexts: int64(100 + 10*i)})
	}
	joined, rows, err := resourceBackendAttribution(operations, a, resourceBackendBoundary(nil))
	if err != nil {
		t.Fatal(err)
	}
	// Each attempt answers its header, scalar descriptor and payload: all nine rows count.
	if len(rows) != 1 || rows[0].Row != resourceIdentity(id) || rows[0].Attribution != "EXCLUSIVE" || rows[0].TemporaryBytes != 15 || rows[0].MemoryContexts != 330 || !slices.Equal(rows[0].Operations, []int{1, 2, 3}) || rows[0].NativeRows != 9 || joined[0].Read != 70 || joined[1].Read != 71 || joined[2].Read != 71 || joined[2].Fill != 2 {
		t.Fatalf("complete-row cost omitted a retry or caller fill: %+v / %+v", rows, joined)
	}
}

func TestResourceAttributionBackendCoverageRequiresEveryMeasuredSource(t *testing.T) {
	t.Parallel()
	warmRow, measuredRow := attributionIdentity(6, 1), attributionIdentity(7, 1)
	warm := attributionSingle(warmRow, 80, 1, 0)
	first, last := attributionSingle(measuredRow, 81, 1, 20), attributionSingle(measuredRow, 81, 2, 40)
	newRow := attributionIdentity(8, 1)
	newConnection := attributionTx(82, 1, 9, 0, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHeader(newRow)),
		attributionFetch("fetch forward 16 from "+auditFillCursor,
			attributionDescriptor(newRow, 6, 2, resourceMeasuredScalarBytes),
			attributionPayload(newRow, 6, 2, resourceMeasuredScalarBytes, 0)))
	sources := []attributionSource{warm, first, last, newConnection}
	log := attributionLog(
		attributionFill(warmRow, 80, 1, warm, 0, 1, true, true),
		attributionFill(measuredRow, 81, 1, first, 0, 2, false, true),
		attributionFill(measuredRow, 81, 2, last, 0, 3, true, true),
		attributionFill(newRow, 82, 1, newConnection, 0, 1, true, true))
	a := resourceFillObservations(log, attributionTxs(sources...))
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	// Include a connection with no earlier recorded statement only through its absence.
	boundary := resourceBackendBoundary(warm.Statements)
	if boundary.Before[warm.Conn] != warm.commit.Ordinal {
		t.Fatalf("boundary did not retain the observed native prefix: %+v", boundary)
	}
	var operations []backendOperation
	for i, s := range sources[1:] {
		operations = append(operations, backendOperation{Serial: i + 1, Conn: s.Conn, PID: s.PID, DeclareOrdinal: s.declare.Ordinal, CloseOrdinal: s.closing.Ordinal, TemporaryBytes: int64(11 + i), MemoryContexts: int64(100 + i)})
	}
	joined, rows, err := resourceBackendAttribution(operations, a, boundary)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || len(joined) != 3 {
		t.Fatalf("warm-up exclusion or new-connection coverage changed: %+v / %+v", rows, joined)
	}
	measuredIndex := slices.IndexFunc(rows, func(r resourceBackendRow) bool { return r.Row == resourceIdentity(measuredRow) })
	newIndex := slices.IndexFunc(rows, func(r resourceBackendRow) bool { return r.Row == resourceIdentity(newRow) })
	if measuredIndex < 0 || newIndex < 0 || rows[measuredIndex].TemporaryBytes != 23 || rows[measuredIndex].MemoryContexts != 201 || !slices.Equal(rows[measuredIndex].Operations, []int{1, 2}) || rows[newIndex].TemporaryBytes != 13 || !slices.Equal(rows[newIndex].Operations, []int{3}) {
		t.Fatalf("complete measured rows lost contributing operations: %+v", rows)
	}
	for _, missing := range []int{0, 1, 2} {
		partial := slices.Delete(slices.Clone(operations), missing, missing+1)
		kept, costs, err := resourceBackendAttribution(partial, a, boundary)
		if err == nil || !strings.Contains(err.Error(), "has no backend operation") || len(costs) != 0 || kept != nil {
			t.Errorf("missing measured operation %d yielded a complete row cost: %+v / %v", missing, costs, err)
		}
	}
	atDeclare := resourceBackendBoundary([]pgrelay.Statement{*warm.declare})
	if _, costs, err := resourceBackendAttribution(operations, a, atDeclare); err != nil || len(costs) != 2 {
		t.Fatalf("a source DECLARE exactly at the excluded boundary needed a backend record: %+v / %v", costs, err)
	}
	duplicate := append(slices.Clone(operations), operations[0])
	if _, costs, err := resourceBackendAttribution(duplicate, a, boundary); err == nil || !strings.Contains(err.Error(), "repeats a native operation") || len(costs) != 0 {
		t.Fatalf("duplicate backend coverage yielded row costs: %+v / %v", costs, err)
	}
	noDeclare := a
	noDeclare.Sources = slices.Clone(a.Sources)
	noDeclare.Sources[2].Native.DeclareOrdinal = -1
	if _, costs, err := resourceBackendAttribution([]backendOperation{operations[0], operations[2]}, noDeclare, boundary); err == nil || !strings.Contains(err.Error(), "DECLARE ordinal -1 has no backend operation") || len(costs) != 0 {
		t.Fatalf("an in-scope source without DECLARE escaped coverage: %+v / %v", costs, err)
	}
}

func TestResourceAttributionBackendBoundaryRejectsStraddlingRows(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	first, last := attributionSingle(id, 90, 1, 0), attributionSingle(id, 90, 2, 20)
	a := resourceFillObservations(attributionLog(
		attributionFill(id, 90, 1, first, 0, 1, false, true),
		attributionFill(id, 90, 2, last, 0, 2, true, true)), attributionTxs(first, last))
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	op := backendOperation{Serial: 1, Conn: last.Conn, PID: last.PID, DeclareOrdinal: 22, CloseOrdinal: 25, TemporaryBytes: 17}
	ops := []backendOperation{op}
	kept, costs, err := resourceBackendAttribution(ops, a, resourceBackendBoundary(first.Statements))
	if err == nil || !strings.Contains(err.Error(), "both sides of the measurement boundary") || len(costs) != 0 || kept != nil {
		t.Fatalf("straddling read was published as a complete-row cost: %+v / %v", costs, err)
	}
	if !reflect.DeepEqual(ops, []backendOperation{op}) {
		t.Fatalf("straddling attribution changed the passed measurement: %+v, want %+v", ops, op)
	}
	// Separate complete reads of the same row cannot turn a warm-up/measured mix into a full cost.
	repeated := attributionSingle(id, 91, 1, 20)
	mixed := resourceFillObservations(attributionLog(
		attributionFill(id, 90, 1, first, 0, 1, true, true),
		attributionFill(id, 91, 1, repeated, 0, 2, true, true)), attributionTxs(first, repeated))
	if _, costs, err := resourceBackendAttribution([]backendOperation{op}, mixed, resourceBackendBoundary(first.Statements)); err == nil || !strings.Contains(err.Error(), "both sides of the measurement boundary") || len(costs) != 0 {
		t.Fatalf("warm-up/measured row mix was published as a complete cost: %+v / %v", costs, err)
	}
}

func TestResourceAttributionZeroRewindRetainsJoinedFill(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	heads := [][]byte{attributionDescriptor(id, 6, 2, resourceMeasuredScalarBytes)}
	for i := int64(0); i <= 4; i++ {
		heads = append(heads, attributionPayload(id, 6, 2, resourceMeasuredScalarBytes, i))
	}
	first := attributionTx(100, 1, 3, 10, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHeader(id)),
		pgrelay.Statement{SQL: "move absolute 15 in " + auditFillCursor},
		attributionFetch("fetch forward 16 from "+auditFillCursor, heads...))
	later := attributionSingle(id, 101, 1, 40)
	a := resourceFillObservations(attributionLog(
		attributionFill(id, 100, 1, first, 0, 2, true, true),
		attributionFill(id, 101, 1, later, 0, 1, true, true)), attributionTxs(first, later))
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	got, known := resourceObservedRewind(resourceIdentity(id), a)
	// The portal moves from header row 1 to 15, then answers the descriptor and pieces 0–4.
	if !known || got.MaxBackward != 0 || got.Row != resourceIdentity(id) || got.Read != 100 || got.Fill != 1 || got.Native != a.Sources[0].Native || got.Native.Conn != 3 || got.Native.PID != first.PID || got.Native.DeclareOrdinal != 12 || got.Traversed != 14 || got.FirstFetchNS != time.Millisecond.Nanoseconds() {
		t.Fatalf("joined zero rewind lost its exact native witness: %+v, known=%t", got, known)
	}
	if got.MoveOrdinal != 0 || got.FetchOrdinal != 0 || got.FromOffset != 0 || got.ToOffset != 0 {
		t.Fatalf("zero rewind invented a backward MOVE or payload position: %+v", got)
	}
	missing := a
	missing.Sources = nil
	if _, known := resourceObservedRewind(resourceIdentity(id), missing); known {
		t.Fatal("missing native association became a known zero rewind")
	}
}
