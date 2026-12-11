//go:build multiprocess

package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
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

// piece -2 is the row header; -1 is a scalar descriptor. length sizes the descriptor
// or the captured payload width, never a payload's zero-valued descriptor metadata.
func attributionHead(id audit.ProjectionIdentity, piece, offset, length, sequence int64, segment int16) []byte {
	cols := make([][]byte, 22)
	cols[0] = slices.Clone(id.SourceGeneration[:])
	cols[1] = binary.BigEndian.AppendUint64(nil, uint64(id.At.UnixMicro()-resourcePostgresEpochMicros))
	cols[2] = binary.BigEndian.AppendUint64(nil, uint64(id.AuditID))
	cols[3] = []byte{0, 0}
	if piece >= -1 {
		cols[3] = []byte{0, 1}
		cols[4] = binary.BigEndian.AppendUint16(nil, uint16(segment))
		cols[5] = binary.BigEndian.AppendUint64(nil, uint64(sequence+piece+1))
		cols[6] = binary.BigEndian.AppendUint64(nil, uint64(sequence))
		cols[7] = binary.BigEndian.AppendUint64(nil, uint64(piece))
		cols[8] = binary.BigEndian.AppendUint64(nil, uint64(offset))
		cols[9] = binary.BigEndian.AppendUint16(nil, uint16(audit.SpanString))
		cols[10] = binary.BigEndian.AppendUint64(nil, 0)
		cols[11] = binary.BigEndian.AppendUint32(nil, 0)
		cols[12] = []byte{0}
		if piece == -1 {
			cols[10] = binary.BigEndian.AppendUint64(nil, uint64(length))
			cols[11] = binary.BigEndian.AppendUint32(nil, audit.MaxProjectionPayloadBytes)
		} else {
			cols[13] = make([]byte, min(int64(128), length-offset))
		}
	} else {
		for i := 14; i < len(cols); i++ {
			cols[i] = binary.BigEndian.AppendUint64(nil, 2)
		}
	}
	head := pgrelay.EncodeDataRow(cols)
	if piece >= 0 {
		dataLengthAt := 2
		for _, col := range cols[:13] {
			dataLengthAt += 4 + len(col)
		}
		// Keep exactly the prefix the relay retains, without allocating the uncaptured payload.
		binary.BigEndian.PutUint32(head[dataLengthAt:], uint32(min(int64(262144), length-offset)))
	}
	return head[:min(len(head), 256)]
}

func attributionTx(read uint64, fill, conn, ordinal int, kind string, fetches ...pgrelay.Statement) pgrelay.Transaction {
	cursor, scroll := auditFillCursor, "scroll"
	if kind == "run" {
		cursor, scroll = auditRunCursor, "no scroll"
	}
	declare := fmt.Sprintf("declare %s %s cursor without hold for WITH selected AS MATERIALIZED (SELECT a.id FROM audit AS a) SELECT * FROM selected /* audit_projection_read %d %d */", cursor, scroll, read, fill)
	statements := []pgrelay.Statement{{SQL: runSQLBegin}, {SQL: runSQLIdle}, {SQL: declare}}
	statements = append(statements, fetches...)
	statements = append(statements, pgrelay.Statement{SQL: "close " + cursor}, pgrelay.Statement{SQL: "commit"})
	at := time.Unix(1800000000, 0)
	for i := range statements {
		s := &statements[i]
		s.Conn, s.PID, s.Ordinal = conn, uint32(conn+100), ordinal+i
		s.Start, s.End, s.Ready, s.Status = at, at.Add(time.Millisecond), at.Add(2*time.Millisecond), 'T'
		for _, h := range s.Heads {
			_, widths := projectionPrefixColumns(h)
			size := int64(7 + 22*4)
			for _, width := range widths {
				size += int64(max(width, 0))
			}
			s.MaxRow = max(s.MaxRow, size)
		}
	}
	statements[len(statements)-1].Status = 'I'
	return pgrelay.Transaction{Conn: conn, PID: uint32(conn + 100), Begin: at, End: at.Add(time.Second), Statements: statements}
}

func attributionFetch(sql string, heads ...[]byte) pgrelay.Statement {
	return pgrelay.Statement{SQL: sql, Rows: len(heads), Heads: heads}
}

func attributionFill(id audit.ProjectionIdentity, read uint64, fill int, tx pgrelay.Transaction, run uint64, windows int, done, success bool) map[string]any {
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

func attributionSingle(id audit.ProjectionIdentity, read uint64, fill, ordinal int) pgrelay.Transaction {
	return attributionTx(read, fill, 3, ordinal, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHead(id, -2, 0, 0, 0, 0)),
		attributionFetch("fetch forward 16 from "+auditFillCursor,
			attributionHead(id, -1, 0, resourceMeasuredScalarBytes, 2, 6),
			attributionHead(id, 0, 0, resourceMeasuredScalarBytes, 2, 6)))
}

func TestResourceAttributionMixedRowsAndRepeatedReads(t *testing.T) {
	t.Parallel()
	a, b := attributionIdentity(7, 1), attributionIdentity(7, 2)
	first, other, repeat := attributionSingle(a, 11, 1, 0), attributionSingle(b, 12, 1, 20), attributionSingle(a, 13, 1, 40)
	log := attributionLog(attributionFill(b, 12, 1, other, 0, 3, true, true), attributionFill(a, 13, 1, repeat, 0, 4, true, true), attributionFill(a, 11, 1, first, 0, 2, true, true))
	got := resourceFillObservations(log, []pgrelay.Transaction{repeat, first, other})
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
	first.Statements[len(first.Statements)-1].SQL = "rollback"
	failed := attributionFill(a, 11, 1, first, 0, 2, false, false)
	retry := resourceFillObservations(attributionLog(failed, attributionFill(a, 13, 1, repeat, 0, 4, true, true)), []pgrelay.Transaction{first, repeat})
	if len(retry.Problems) != 0 || len(retry.Reads) != 2 || !retry.Reads[0].Failed || retry.Reads[0].Complete || !retry.Reads[1].Complete || retry.Reads[0].Read == retry.Reads[1].Read {
		t.Fatalf("failed attempt and retry lost their identities: %+v", retry)
	}
}

func TestResourceAttributionRejectsMissingAmbiguousAndForeignJoins(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	for _, name := range []string{"missing label", "malformed label", "duplicate label suffix", "missing log", "duplicate log", "duplicate native operation", "missing native header", "foreign generation", "foreign time", "wrong backend", "missing window count", "fill gap", "mixed rows in one transaction"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tx := attributionSingle(id, 11, 1, 0)
			line := attributionFill(id, 11, 1, tx, 0, 2, true, true)
			lines, txs := []map[string]any{line}, []pgrelay.Transaction{tx}
			switch name {
			case "missing label":
				tx.Statements[2].SQL = strings.Split(tx.Statements[2].SQL, " /*")[0]
			case "malformed label":
				tx.Statements[2].SQL = strings.Replace(tx.Statements[2].SQL, "read 11", "read 011", 1)
			case "duplicate label suffix":
				tx.Statements[2].SQL += " /* audit_projection_read 11 1 */"
			case "missing log":
				lines = nil
			case "duplicate log":
				lines = append(lines, line)
			case "duplicate native operation":
				txs = append(txs, attributionSingle(id, 11, 1, 20))
			case "missing native header":
				tx.Statements[3].Heads = nil
			case "foreign generation":
				line["generation"] = resourceIdentity(attributionIdentity(7, 2)).Generation
			case "foreign time":
				line["at"] = id.At.Add(time.Microsecond).Format(time.RFC3339Nano)
			case "wrong backend":
				line["backend_pid"] = tx.PID + 1
			case "missing window count":
				delete(line, "window_calls")
			case "fill gap":
				line["fill"] = 2
			case "mixed rows in one transaction":
				tx.Statements[4].Heads[0] = attributionHead(attributionIdentity(8, 1), 0, 0, resourceMeasuredScalarBytes, 2, 6)
			}
			got := resourceFillObservations(attributionLog(lines...), txs)
			status, _ := got.selectionStatus()
			if status == auditPass || len(got.Problems) == 0 {
				t.Fatalf("%s was treated as an attributed pass: %+v", name, got)
			}
		})
	}
}

func TestResourceAttributionSharedRunAndFallbackCosts(t *testing.T) {
	t.Parallel()
	a, b, c := attributionIdentity(7, 1), attributionIdentity(8, 1), attributionIdentity(9, 1)
	run := attributionTx(20, 0, 4, 10, "run", attributionFetch(runSQLFetch, attributionHead(a, -2, 0, 0, 0, 0), attributionHead(b, -2, 0, 0, 0, 0)))
	fallback := attributionSingle(b, 23, 1, 50)
	log := attributionLog(map[string]any{"message": "audit projection run", "read": 20, "backend_pid": run.PID, "selected_rows": []audit.ProjectionIdentity{a, b, c}}, attributionFill(a, 21, 1, run, 20, 2, true, true), attributionFill(b, 22, 1, run, 20, 0, false, false), attributionFill(b, 23, 1, fallback, 0, 3, true, true))
	got := resourceFillObservations(log, []pgrelay.Transaction{run, fallback})
	if len(got.Problems) != 0 || len(got.Sources[0].Selected) != 3 || len(got.Sources[0].Fetched) != 2 || len(got.Reads) != 3 {
		t.Fatalf("shared source/fallback lost actual membership: %+v", got)
	}
	ops := []backendOperation{
		{PID: run.PID, Conn: run.Conn, DeclareOrdinal: 12, CloseOrdinal: 14, Serial: 1, TemporaryBytes: 100, MemoryContexts: 300, BaselineRSS: 10, VmHWM: 40, AnonPeak: 20, SharedPeak: 5},
		{PID: fallback.PID, Conn: fallback.Conn, DeclareOrdinal: 52, CloseOrdinal: 55, Serial: 2, TemporaryBytes: 17, MemoryContexts: 50, BaselineRSS: 10, VmHWM: 35, AnonPeak: 15, SharedPeak: 3},
	}
	joined, rows, err := resourceBackendAttribution(ops, got, resourceMeasurementBoundary{})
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
	if _, rows, err := resourceBackendAttribution(bad, got, resourceMeasurementBoundary{}); err == nil || len(rows) != 0 {
		t.Fatalf("missing backend/native association yielded costs: %+v, %v", rows, err)
	}
	ambiguous := got
	ambiguous.Sources = append(slices.Clone(got.Sources), got.Sources[0])
	if _, rows, err := resourceBackendAttribution(ops, ambiguous, resourceMeasurementBoundary{}); err == nil || len(rows) != 0 {
		t.Fatalf("ambiguous backend/native association yielded costs: %+v, %v", rows, err)
	}
}

func TestResourceAttributionScalarRewindIsolation(t *testing.T) {
	t.Parallel()
	measured, foreign := attributionIdentity(7, 1), attributionIdentity(8, 1)
	piece := func(id audit.ProjectionIdentity, high bool, length, sequence int64, segment int16) []byte {
		if high {
			return attributionHead(id, 4, 4*262144, length, sequence, segment)
		}
		return attributionHead(id, 0, 0, length, sequence, segment)
	}
	transaction := func(id audit.ProjectionIdentity, read uint64, fill, ordinal int, length int64, replay, high bool) pgrelay.Transaction {
		heads := [][]byte{attributionHead(id, -1, 0, length, 2, 6)}
		last := int64(0)
		if high {
			last = 4
		}
		for i := int64(0); i <= last; i++ {
			heads = append(heads, attributionHead(id, i, i*262144, length, 2, 6))
		}
		fetches := []pgrelay.Statement{attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHead(id, -2, 0, 0, 0, 0)), {SQL: "move absolute 15 in " + auditFillCursor}, attributionFetch("fetch forward 16 from "+auditFillCursor, heads...)}
		if replay {
			fetches = append(fetches, pgrelay.Statement{SQL: "move absolute 16 in " + auditFillCursor}, attributionFetch("fetch forward 16 from "+auditFillCursor, piece(id, false, length, 2, 6)))
		}
		return attributionTx(read, fill, 3, ordinal, "fill", fetches...)
	}
	large := transaction(foreign, 30, 1, 0, 160<<20, true, true)
	first := transaction(measured, 31, 1, 20, resourceMeasuredScalarBytes, false, true)
	repeat := transaction(measured, 32, 1, 40, resourceMeasuredScalarBytes, false, false)
	log := attributionLog(attributionFill(foreign, 30, 1, large, 0, 2, true, true), attributionFill(measured, 31, 1, first, 0, 2, true, true), attributionFill(measured, 32, 1, repeat, 0, 2, true, true))
	txs := []pgrelay.Transaction{large, first, repeat}
	joined := resourceFillObservations(log, txs)
	got, known := resourceObservedRewind(txs, resourceIdentity(measured), joined)
	if !known || got.MaxBackward != 0 {
		t.Fatalf("foreign large scalar/repeated read supplied rewind: %+v, joined=%+v", got, joined)
	}
	// Nor can two caller fills of one complete read supply a same-fill rewind.
	secondFill := transaction(measured, 31, 2, 40, resourceMeasuredScalarBytes, false, false)
	// A real continuation can fetch only payloads; its descriptor belongs to this read.
	secondFill.Statements[5].Heads = secondFill.Statements[5].Heads[1:]
	secondFill.Statements[5].Rows--
	joined = resourceFillObservations(attributionLog(attributionFill(measured, 31, 1, first, 0, 2, false, true), attributionFill(measured, 31, 2, secondFill, 0, 2, true, true)), []pgrelay.Transaction{first, secondFill})
	if got, known = resourceObservedRewind([]pgrelay.Transaction{first, secondFill}, resourceIdentity(measured), joined); !known || got.MaxBackward != 0 {
		t.Fatalf("separate fills supplied rewind: %+v, %+v", got, joined)
	}
	positive := transaction(measured, 33, 1, 60, resourceMeasuredScalarBytes, true, true)
	joined = resourceFillObservations(attributionLog(attributionFill(measured, 33, 1, positive, 0, 3, true, true)), []pgrelay.Transaction{positive})
	got, known = resourceObservedRewind([]pgrelay.Transaction{positive}, resourceIdentity(measured), joined)
	if !known || got.MaxBackward != 5*262144 || got.Read != 33 || got.Fill != 1 || got.Segment != 6 || got.Sequence != 2 || got.MoveOrdinal != 66 || got.FetchOrdinal != 67 || got.Native.DeclareOrdinal != 62 || got.FromOffset != 5*262144 || got.ToOffset != 0 || got.FromOrdinal != 21 || got.ToOrdinal != 17 {
		t.Fatalf("same-fill scalar witness lost its exact coordinates: %+v / %+v", got, joined)
	}
	for _, dimension := range []string{"segment", "sequence", "scalar length", "scalar kind", "no backward MOVE", "missing join"} {
		t.Run(dimension, func(t *testing.T) {
			tx := transaction(measured, 33, 1, 60, resourceMeasuredScalarBytes, true, true)
			switch dimension {
			case "segment":
				tx.Statements[7].Heads = [][]byte{
					attributionHead(measured, -1, 0, resourceMeasuredScalarBytes, 2, 7),
					piece(measured, false, resourceMeasuredScalarBytes, 2, 7)}
				tx.Statements[7].Rows = len(tx.Statements[7].Heads)
			case "sequence":
				tx.Statements[7].Heads = [][]byte{
					attributionHead(measured, -1, 0, resourceMeasuredScalarBytes, 3, 6),
					piece(measured, false, resourceMeasuredScalarBytes, 3, 6)}
				tx.Statements[7].Rows = len(tx.Statements[7].Heads)
			case "scalar length":
				// The whole other scalar, descriptor included, has the wrong decoded length.
				tx = transaction(measured, 33, 1, 60, 160<<20, true, true)
			case "scalar kind":
				for _, statement := range []int{5, 7} {
					for _, head := range tx.Statements[statement].Heads {
						c, _ := projectionPrefixColumns(head)
						binary.BigEndian.PutUint16(c[9], uint16(audit.SpanNumber))
					}
				}
			case "no backward MOVE":
				tx.Statements[6].SQL = "move absolute 30 in " + auditFillCursor
			}
			log := attributionLog(attributionFill(measured, 33, 1, tx, 0, 3, true, true))
			if dimension == "missing join" {
				log = ""
			}
			a := resourceFillObservations(log, []pgrelay.Transaction{tx})
			w, known := resourceObservedRewind([]pgrelay.Transaction{tx}, resourceIdentity(measured), a)
			if dimension == "missing join" && known || dimension != "missing join" && (!known || w.MaxBackward != 0) {
				t.Errorf("%s supplied a scalar rewind: %+v, known=%t", dimension, w, known)
			}
		})
	}
	t.Run("native descriptor association", func(t *testing.T) {
		for _, missing := range []string{"missing descriptor", "descriptor from another read", "conflicting descriptor", "descriptor ordinal", "payload offset", "payload descriptor metadata"} {
			t.Run(missing, func(t *testing.T) {
				tx := transaction(measured, 33, 1, 60, resourceMeasuredScalarBytes, true, true)
				switch missing {
				case "missing descriptor", "descriptor from another read":
					tx.Statements[5].Heads = tx.Statements[5].Heads[1:]
					tx.Statements[5].Rows--
				case "conflicting descriptor":
					tx.Statements[7].Heads = append(tx.Statements[7].Heads,
						attributionHead(measured, -1, 0, resourceMeasuredScalarBytes+1, 2, 6))
					tx.Statements[7].Rows++
				case "descriptor ordinal":
					c, _ := projectionPrefixColumns(tx.Statements[5].Heads[0])
					binary.BigEndian.PutUint64(c[5], 3)
				case "payload offset":
					c, _ := projectionPrefixColumns(tx.Statements[7].Heads[0])
					binary.BigEndian.PutUint64(c[8], 1)
				case "payload descriptor metadata":
					c, _ := projectionPrefixColumns(tx.Statements[7].Heads[0])
					binary.BigEndian.PutUint64(c[10], uint64(resourceMeasuredScalarBytes))
					binary.BigEndian.PutUint32(c[11], audit.MaxProjectionPayloadBytes)
				}
				txs := []pgrelay.Transaction{tx}
				lines := []map[string]any{attributionFill(measured, 33, 1, tx, 0, 3, true, true)}
				if missing == "descriptor from another read" {
					other := attributionSingle(measured, 34, 1, 80)
					txs = append(txs, other)
					lines = append(lines, attributionFill(measured, 34, 1, other, 0, 1, true, true))
				}
				a := resourceFillObservations(attributionLog(lines...), txs)
				if len(a.Problems) != 0 {
					t.Fatal(a.Problems)
				}
				w, known := resourceObservedRewind(txs, resourceIdentity(measured), a)
				if known || w.MaxBackward != 0 || w.Read != 33 || w.Native != a.Sources[0].Native || w.Traversed == 0 || w.FirstFetchNS != time.Millisecond.Nanoseconds() {
					t.Fatalf("%s invented descriptor-bound evidence or lost safe fill metrics: %+v, known=%t", missing, w, known)
				}
			})
		}
	})
}

func TestResourceAttributionRunIdentityIsolation(t *testing.T) {
	t.Parallel()
	target, foreign := attributionIdentity(7, 1), attributionIdentity(7, 2)
	tail := attributionIdentity(8, 2)
	run := attributionTx(40, 0, 4, 0, "run",
		attributionFetch(runSQLFetch, attributionHead(foreign, -2, 0, 0, 0, 0)),
		attributionFetch(runSQLFetch, attributionHead(tail, -2, 0, 0, 0, 0)))
	if served, open := resourceRunServedOpen([]pgrelay.Transaction{run}, target); served || open {
		t.Fatalf("another generation with the same audit id served target: served=%t open=%t", served, open)
	}
	if served, open := resourceRunServedOpen([]pgrelay.Transaction{run}, foreign); !served || !open {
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
	if served, open := resourceRunServedOpen([]pgrelay.Transaction{run}, later); served || open {
		t.Fatalf("another time borrowed run membership: %t %t", served, open)
	}
}

func TestResourceAttributionBackendLogWindows(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	first, second := attributionSingle(id, 51, 1, 0), attributionSingle(id, 52, 1, 20)
	at := first.Begin
	first.End, second.End = at.Add(3*time.Millisecond), at.Add(9*time.Millisecond)
	a := resourceFillObservations(attributionLog(attributionFill(id, 51, 1, first, 0, 1, true, true), attributionFill(id, 52, 1, second, 0, 1, true, true)), []pgrelay.Transaction{first, second})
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
	if err := resourceBackendLogCosts(observed, a.Sources, logs); err != nil {
		t.Fatal(err)
	}
	if observed[0].TemporaryBytes != 11 || observed[0].MemoryContexts != 100 || observed[1].TemporaryBytes != 17 || observed[1].MemoryContexts != 200 {
		t.Fatalf("resource logs lost their exact operation windows: %+v", observed)
	}
	// Coarse timestamps can overlap two real operations. Neither receives an invented split.
	ambiguous := slices.Clone(a.Sources)
	ambiguous[0].End = at.Add(6 * time.Millisecond)
	observed = slices.Clone(ops)
	err := resourceBackendLogCosts(observed, ambiguous, []auditPGLog{{PID: first.PID, At: at.Add(5 * time.Millisecond), Kind: "temp", Bytes: 31}})
	if err == nil || !strings.Contains(err.Error(), "2 operation candidates") || observed[0].TemporaryBytes != 0 || observed[1].TemporaryBytes != 0 {
		t.Fatalf("ambiguous resource log was attributed: %+v / %v", observed, err)
	}
	err = resourceBackendLogCosts(slices.Clone(ops), a.Sources, []auditPGLog{{PID: first.PID, At: at.Add(4 * time.Millisecond), Kind: "temp", Bytes: 31}})
	if err == nil || !strings.Contains(err.Error(), "0 operation candidates") {
		t.Fatalf("out-of-operation resource cost was silently zeroed: %v", err)
	}
}

func TestResourceAttributionRunMembershipMissingOrAmbiguous(t *testing.T) {
	t.Parallel()
	a, b := attributionIdentity(7, 1), attributionIdentity(8, 1)
	for _, name := range []string{"missing membership", "duplicate membership", "missing row time", "foreign membership", "repeated member"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := attributionTx(60, 0, 4, 0, "run", attributionFetch(runSQLFetch, attributionHead(a, -2, 0, 0, 0, 0)))
			membership := map[string]any{"message": "audit projection run", "read": 60, "backend_pid": run.PID, "selected_rows": []audit.ProjectionIdentity{a, b}}
			lines := []map[string]any{membership, attributionFill(a, 61, 1, run, 60, 2, true, true)}
			switch name {
			case "missing membership":
				lines = lines[1:]
			case "duplicate membership":
				lines = append(lines, membership)
			case "missing row time":
				membership["selected_rows"] = []map[string]any{{"SourceGeneration": a.SourceGeneration, "AuditID": a.AuditID}}
			case "foreign membership":
				membership["selected_rows"] = []audit.ProjectionIdentity{attributionIdentity(7, 2), b}
			case "repeated member":
				membership["selected_rows"] = []audit.ProjectionIdentity{a, a}
			}
			got := resourceFillObservations(attributionLog(lines...), []pgrelay.Transaction{run})
			status, _ := got.selectionStatus()
			if status != auditUnknown || len(got.Problems) == 0 || len(got.Sources) != 1 {
				t.Fatalf("%s borrowed a native association: %+v", name, got)
			}
			op := backendOperation{Serial: 1, PID: run.PID, Conn: run.Conn, DeclareOrdinal: 2, CloseOrdinal: 4, TemporaryBytes: 100}
			if _, costs, err := resourceBackendAttribution([]backendOperation{op}, got, resourceMeasurementBoundary{}); err == nil || len(costs) != 0 {
				t.Fatalf("%s fabricated row costs: %+v / %v", name, costs, err)
			}
		})
	}
}

func TestResourceAttributionCompleteRowCostsAcrossRetries(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	failed, first, last := attributionSingle(id, 70, 1, 0), attributionSingle(id, 71, 1, 20), attributionSingle(id, 71, 2, 40)
	failed.Statements[len(failed.Statements)-1].SQL = "rollback"
	failed.Statements[len(failed.Statements)-2].Code = "57014"
	failed.Statements[len(failed.Statements)-2].Status = 'E'
	txs := []pgrelay.Transaction{failed, first, last}
	log := attributionLog(attributionFill(id, 71, 2, last, 0, 4, true, true), attributionFill(id, 70, 1, failed, 0, 2, false, false), attributionFill(id, 71, 1, first, 0, 3, false, true))
	a := resourceFillObservations(log, txs)
	if len(a.Problems) != 0 || len(a.Reads) != 2 || !a.Reads[0].Failed || !a.Reads[1].Complete || a.Reads[1].CallerFills != 2 || a.Reads[1].Windows != 7 {
		t.Fatalf("retry/complete read lost its fills: %+v", a)
	}
	if a.Sources[0].Native.CloseOrdinal != 5 || a.Sources[0].Native.EndOrdinal != 6 {
		t.Fatalf("failed CLOSE must end the resource observation before its later ROLLBACK: %+v", a.Sources[0].Native)
	}
	var operations []backendOperation
	for i, tx := range txs {
		operations = append(operations, backendOperation{Serial: i + 1, PID: tx.PID, Conn: tx.Conn, DeclareOrdinal: tx.Statements[2].Ordinal, CloseOrdinal: tx.Statements[len(tx.Statements)-2].Ordinal, TemporaryBytes: int64(3 + 2*i), MemoryContexts: int64(100 + 10*i)})
	}
	joined, rows, err := resourceBackendAttribution(operations, a, resourceMeasurementBoundary{})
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
		attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHead(newRow, -2, 0, 0, 0, 0)),
		attributionFetch("fetch forward 16 from "+auditFillCursor,
			attributionHead(newRow, -1, 0, resourceMeasuredScalarBytes, 2, 6),
			attributionHead(newRow, 0, 0, resourceMeasuredScalarBytes, 2, 6)))
	txs := []pgrelay.Transaction{warm, first, last, newConnection}
	log := attributionLog(
		attributionFill(warmRow, 80, 1, warm, 0, 1, true, true),
		attributionFill(measuredRow, 81, 1, first, 0, 2, false, true),
		attributionFill(measuredRow, 81, 2, last, 0, 3, true, true),
		attributionFill(newRow, 82, 1, newConnection, 0, 1, true, true))
	a := resourceFillObservations(log, txs)
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	// Include a connection with no earlier recorded statement only through its absence.
	boundary := resourceBackendBoundary(warm.Statements)
	if boundary[warm.Conn] != warm.Statements[len(warm.Statements)-1].Ordinal {
		t.Fatalf("boundary did not retain the observed native prefix: %+v", boundary)
	}
	var operations []backendOperation
	for i, tx := range txs[1:] {
		operations = append(operations, backendOperation{Serial: i + 1, Conn: tx.Conn, PID: tx.PID, DeclareOrdinal: tx.Statements[2].Ordinal, CloseOrdinal: tx.Statements[len(tx.Statements)-2].Ordinal, TemporaryBytes: int64(11 + i), MemoryContexts: int64(100 + i)})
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
		if err == nil || !strings.Contains(err.Error(), "has no backend operation") || len(costs) != 0 || len(kept) != 2 {
			t.Errorf("missing measured operation %d yielded a complete row cost: %+v / %v", missing, costs, err)
		}
	}
	atDeclare := resourceBackendBoundary(warm.Statements[:3])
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
		attributionFill(id, 90, 2, last, 0, 2, true, true)), []pgrelay.Transaction{first, last})
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	op := backendOperation{Serial: 1, Conn: last.Conn, PID: last.PID, DeclareOrdinal: 22, CloseOrdinal: 25, TemporaryBytes: 17}
	kept, costs, err := resourceBackendAttribution([]backendOperation{op}, a, resourceBackendBoundary(first.Statements))
	if err == nil || !strings.Contains(err.Error(), "both sides of the measurement boundary") || len(costs) != 0 || len(kept) != 1 || kept[0].TemporaryBytes != 17 {
		t.Fatalf("straddling read was published as a complete-row cost: %+v / %v", costs, err)
	}
	// Separate complete reads of the same row cannot turn a warm-up/measured mix into a full cost.
	repeated := attributionSingle(id, 91, 1, 20)
	mixed := resourceFillObservations(attributionLog(
		attributionFill(id, 90, 1, first, 0, 1, true, true),
		attributionFill(id, 91, 1, repeated, 0, 2, true, true)), []pgrelay.Transaction{first, repeated})
	if _, costs, err := resourceBackendAttribution([]backendOperation{op}, mixed, resourceBackendBoundary(first.Statements)); err == nil || !strings.Contains(err.Error(), "both sides of the measurement boundary") || len(costs) != 0 {
		t.Fatalf("warm-up/measured row mix was published as a complete cost: %+v / %v", costs, err)
	}
}

func TestResourceAttributionZeroRewindRetainsJoinedFill(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	heads := [][]byte{attributionHead(id, -1, 0, resourceMeasuredScalarBytes, 2, 6)}
	for i := int64(0); i <= 4; i++ {
		heads = append(heads, attributionHead(id, i, i*262144, resourceMeasuredScalarBytes, 2, 6))
	}
	first := attributionTx(100, 1, 3, 10, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, attributionHead(id, -2, 0, 0, 0, 0)),
		pgrelay.Statement{SQL: "move absolute 15 in " + auditFillCursor},
		attributionFetch("fetch forward 16 from "+auditFillCursor, heads...))
	later := attributionSingle(id, 101, 1, 40)
	a := resourceFillObservations(attributionLog(
		attributionFill(id, 100, 1, first, 0, 2, true, true),
		attributionFill(id, 101, 1, later, 0, 1, true, true)), []pgrelay.Transaction{first, later})
	if len(a.Problems) != 0 {
		t.Fatal(a.Problems)
	}
	got, known := resourceObservedRewind([]pgrelay.Transaction{first, later}, resourceIdentity(id), a)
	// The portal moves from header row 1 to 15, then answers the descriptor and pieces 0–4.
	if !known || got.MaxBackward != 0 || got.Row != resourceIdentity(id) || got.Read != 100 || got.Fill != 1 || got.Native != a.Sources[0].Native || got.Native.Conn != 3 || got.Native.PID != first.PID || got.Native.DeclareOrdinal != 12 || got.Traversed != 14 || got.FirstFetchNS != time.Millisecond.Nanoseconds() {
		t.Fatalf("joined zero rewind lost its exact native witness: %+v, known=%t", got, known)
	}
	if got.MoveOrdinal != 0 || got.FetchOrdinal != 0 || got.FromOffset != 0 || got.ToOffset != 0 {
		t.Fatalf("zero rewind invented a backward MOVE or payload position: %+v", got)
	}
	missing := a
	missing.Sources = nil
	if _, known := resourceObservedRewind([]pgrelay.Transaction{first, later}, resourceIdentity(id), missing); known {
		t.Fatal("missing native association became a known zero rewind")
	}
}
