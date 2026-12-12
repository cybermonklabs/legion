//go:build multiprocess

package main

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	resourcePostgresEpochMicros int64 = 946_684_800_000_000
	resourceMeasuredScalarBytes int64 = 8_388_641
)

// These are the safe join columns of the fill logs and relay records. Neither SQL,
// parameters nor native payloads are retained in the attribution evidence.
type resourceRowIdentity struct {
	Generation string `json:"generation"`
	At         string `json:"at"`
	AuditID    int64  `json:"audit_id"`
}

func resourceIdentity(id audit.ProjectionIdentity) resourceRowIdentity {
	return resourceRowIdentity{audit.SourceGeneration(id.SourceGeneration).String(), id.At.UTC().Format(time.RFC3339Nano), id.AuditID}
}

// The columns of a native row of a projection's source query, by position: the audit row's
// identity and the record kind; on a span row, its coordinates, its descriptor metadata and its
// data; on the header, from resourceColumnCounts on, each segment's span count.
const (
	resourceColumnGeneration = iota
	resourceColumnAt
	resourceColumnAuditID
	resourceColumnKind
	resourceColumnSegment
	resourceColumnOrdinal
	resourceColumnSequence
	resourceColumnPiece
	resourceColumnOffset
	resourceColumnSpanKind
	resourceColumnLength
	resourceColumnPieceBytes
	resourceColumnBoolean
	resourceColumnData
	resourceColumnCounts
	resourceColumns = 22
)

// The record kinds of a native row: its audit row's header, or one span of its projection.
const (
	resourceHeaderRecord int16 = iota
	resourceSpanRecord
)

// resourceColumnWidth is the binary width of each fixed-width column, by position.
var resourceColumnWidth = [resourceColumnData]int{
	resourceColumnGeneration: 16, resourceColumnAt: 8, resourceColumnAuditID: 8, resourceColumnKind: 2,
	resourceColumnSegment: 2, resourceColumnOrdinal: 8, resourceColumnSequence: 8, resourceColumnPiece: 8,
	resourceColumnOffset: 8, resourceColumnSpanKind: 2, resourceColumnLength: 8, resourceColumnPieceBytes: 4,
	resourceColumnBoolean: 1,
}

// resourceNativeHead is a kept native DataRow head of a projection's source query, decoded: its
// audit row and record kind; where placed, its segment and ordinal, each -1 where both are NULL,
// as on the header; and where span, a span row's other coordinates, its descriptor metadata and
// its data column's width, which can count bytes beyond the kept head. It holds no payload byte.
type resourceNativeHead struct {
	row          resourceRowIdentity
	kind         int16
	placed, span bool
	segment      int16
	ordinal      int64
	sequence     int64
	piece        int64
	offset       int64
	spanKind     int16
	length       int64
	pieceBytes   int32
	boolean      bool
	payloadWidth int32
}

// resourceNativeHeadOf decodes head, of which projectionPrefixColumns reads the complete leading
// columns. It is false where the row's identity does not decode to a positive audit id; a column
// of another width than resourceColumnWidth leaves placed or span false.
func resourceNativeHeadOf(head []byte) (resourceNativeHead, bool) {
	c, widths := projectionPrefixColumns(head)
	fixed := func(from, through int) bool {
		for i := from; i <= through; i++ {
			if i >= len(c) || len(c[i]) != resourceColumnWidth[i] {
				return false
			}
		}
		return true
	}
	if !fixed(resourceColumnGeneration, resourceColumnKind) {
		return resourceNativeHead{}, false
	}
	micros := int64(binary.BigEndian.Uint64(c[resourceColumnAt]))
	// Reject timestamptz infinities and overflow before translating PostgreSQL's epoch.
	if micros > math.MaxInt64-resourcePostgresEpochMicros || micros == math.MinInt64 {
		return resourceNativeHead{}, false
	}
	id := audit.ProjectionIdentity{AuditID: int64(binary.BigEndian.Uint64(c[resourceColumnAuditID])), At: time.UnixMicro(micros + resourcePostgresEpochMicros)}
	if id.AuditID <= 0 {
		return resourceNativeHead{}, false
	}
	copy(id.SourceGeneration[:], c[resourceColumnGeneration])
	h := resourceNativeHead{row: resourceIdentity(id), kind: int16(binary.BigEndian.Uint16(c[resourceColumnKind])), segment: -1, ordinal: -1}
	switch {
	case fixed(resourceColumnSegment, resourceColumnOrdinal):
		h.placed = true
		h.segment = int16(binary.BigEndian.Uint16(c[resourceColumnSegment]))
		h.ordinal = int64(binary.BigEndian.Uint64(c[resourceColumnOrdinal]))
	case len(c) > resourceColumnOrdinal:
		h.placed = c[resourceColumnSegment] == nil && c[resourceColumnOrdinal] == nil
	}
	if !fixed(resourceColumnSegment, resourceColumnBoolean) || len(widths) <= resourceColumnData || c[resourceColumnBoolean][0] > 1 {
		return h, true
	}
	h.span = true
	h.sequence = int64(binary.BigEndian.Uint64(c[resourceColumnSequence]))
	h.piece = int64(binary.BigEndian.Uint64(c[resourceColumnPiece]))
	h.offset = int64(binary.BigEndian.Uint64(c[resourceColumnOffset]))
	h.spanKind = int16(binary.BigEndian.Uint16(c[resourceColumnSpanKind]))
	h.length = int64(binary.BigEndian.Uint64(c[resourceColumnLength]))
	h.pieceBytes = int32(binary.BigEndian.Uint32(c[resourceColumnPieceBytes]))
	h.boolean = c[resourceColumnBoolean][0] != 0
	h.payloadWidth = widths[resourceColumnData]
	return h, true
}

type resourceFillKey struct {
	Read uint64 `json:"read"`
	Fill int    `json:"fill"`
}

// resourceProjectionLabel accepts only the complete, canonical numeric DECLARE suffix.
// Malformed, repeated or missing labels never fall back to PID, time or operation order.
func resourceProjectionLabel(sql string) (resourceFillKey, bool) {
	const prefix = " /* audit_projection_read "
	base, tail, found := strings.Cut(sql, prefix)
	if !found || base == "" || strings.Contains(tail, prefix) || !strings.HasSuffix(tail, " */") {
		return resourceFillKey{}, false
	}
	r, f, found := strings.Cut(strings.TrimSuffix(tail, " */"), " ")
	read, re := strconv.ParseUint(r, 10, 64)
	fill, fe := strconv.Atoi(f)
	if !found || re != nil || fe != nil || read == 0 || fill < 0 || strconv.FormatUint(read, 10) != r || strconv.Itoa(fill) != f {
		return resourceFillKey{}, false
	}
	return resourceFillKey{read, fill}, true
}

type resourceNativeOperation struct {
	Conn           int    `json:"conn"`
	PID            uint32 `json:"pid"`
	BeginOrdinal   int    `json:"begin_ordinal"`
	DeclareOrdinal int    `json:"declare_ordinal"`
	CloseOrdinal   int    `json:"source_close_ordinal"`
	EndOrdinal     int    `json:"end_ordinal"`
}

type resourceNativeMove struct {
	StatementOrdinal int   `json:"statement_ordinal"`
	From             int64 `json:"from_native_row"`
	To               int64 `json:"to_native_row"`
}

// resourcePortal follows a source operation's portal through its statements: at is the native
// row it stands on, 0 before its first.
type resourcePortal struct{ at int64 }

// step moves p over q, the normalized text of a statement that answered rows native rows. A per-row
// fill's MOVE ABSOLUTE puts p on its target (moved). A FETCH of either portal answers the rows
// after from, which is where p stood or 0 on FETCH ABSOLUTE 1, and leaves p on its last row
// (fetched). Any other statement leaves p where it stands.
func (p *resourcePortal) step(q string, rows int) (from int64, moved, fetched bool) {
	from = p.at
	if target, ok := exportAbsolute(q, "move absolute ", " in "+auditFillCursor); ok {
		p.at = target
		return from, true, false
	}
	if !strings.HasPrefix(q, "fetch ") || !auditProjectionSQL(q) {
		return from, false, false
	}
	if q == "fetch absolute 1 from "+auditFillCursor {
		from = 0
	}
	p.at = from + int64(rows)
	return from, false, true
}

// resourceFetch is one FETCH of a per-row fill's portal: its statement ordinal; move, the index in
// the operation's Moves of the MOVE ABSOLUTE that was the portal's step right before it, -1 where
// there was none; and the native rows whose kept heads decoded, in order.
type resourceFetch struct {
	ordinal int
	move    int
	rows    []resourceFetchedRow
}

// resourceFetchedRow is one native row a FETCH answered: the portal's row number for it and its
// decoded kept head.
type resourceFetchedRow struct {
	position int64
	head     resourceNativeHead
}

type resourceSourceObservation struct {
	resourceFillKey
	Native       resourceNativeOperation `json:"native"`
	Kind         string                  `json:"kind"`
	Selected     []resourceRowIdentity   `json:"selected_rows"`
	Fetched      []resourceRowIdentity   `json:"fetched_rows"`
	Begin, End   time.Time
	NativeRows   int                  `json:"native_rows"`
	MaxRow       int64                `json:"max_encoded_datarow_bytes"`
	Statements   int                  `json:"statements"`
	Selections   int                  `json:"selections"`
	Declares     int                  `json:"declares"`
	Fetches      int                  `json:"fetches"`
	FirstFetchNS int64                `json:"first_fetch_ns"`
	Moves        []resourceNativeMove `json:"moves,omitempty"`
	Closed       bool                 `json:"closed"`
	Joined       bool                 `json:"joined"`
	// answered holds each FETCH of a per-row fill's portal with the native rows it answered
	// (resourceFetch), which resourceObservedRewind reads; a run keeps none, and the evidence does
	// not keep it.
	answered []resourceFetch
}

type resourceFillObservation struct {
	resourceFillKey
	Row        resourceRowIdentity      `json:"row"`
	Run        uint64                   `json:"run,omitempty"`
	PID        uint32                   `json:"backend_pid"`
	Bytes      int                      `json:"bytes"`
	Windows    int                      `json:"window_calls"`
	Statements int                      `json:"statements"`
	Done       bool                     `json:"done"`
	Success    bool                     `json:"success"`
	Native     *resourceNativeOperation `json:"native,omitempty"`
}

type resourceReadObservation struct {
	Row         resourceRowIdentity `json:"row"`
	Read        uint64              `json:"read"`
	Run         uint64              `json:"run,omitempty"`
	CallerFills int                 `json:"caller_fills"`
	Windows     int                 `json:"window_calls"`
	Bytes       int64               `json:"bytes"`
	Complete    bool                `json:"complete"`
	Failed      bool                `json:"failed"`
}

type resourceAttribution struct {
	Fills              []resourceFillObservation   `json:"fills"`
	Reads              []resourceReadObservation   `json:"reads"`
	Sources            []resourceSourceObservation `json:"source_operations"`
	Problems           []string                    `json:"unknown_associations,omitempty"`
	SelectionViolation bool                        `json:"selection_violation"`
}

func resourceLogInt(m map[string]any, key string) (int64, bool) {
	n, ok := m[key].(float64)
	if !ok || math.IsNaN(n) || n < 0 || n > 9007199254740991 || math.Trunc(n) != n {
		return 0, false
	}
	return int64(n), true
}

func resourceLogIdentity(m map[string]any) (resourceRowIdentity, bool) {
	generation, g := m["generation"].(string)
	at, a := m["at"].(string)
	id, i := resourceLogInt(m, "audit_id")
	t, err := time.Parse(time.RFC3339Nano, at)
	// The generation parser also rejects noncanonical UUID spellings.
	if _, err := audit.ParseSourceGeneration(generation); err != nil {
		return resourceRowIdentity{}, false
	}
	return resourceRowIdentity{generation, t.UTC().Format(time.RFC3339Nano), id}, g && a && i && id > 0 && err == nil && t.Nanosecond()%1000 == 0
}

func resourceAppendRow(rows []resourceRowIdentity, row resourceRowIdentity) []resourceRowIdentity {
	if !slices.Contains(rows, row) {
		rows = append(rows, row)
	}
	return rows
}

// resourceFillObservations joins each logged caller fill to its actual DECLARE and decoded
// native identities. Run selection membership is explicit, including selected/prefetched rows
// that later leave the run. Repeated reads and failed retries have different read numbers.
func resourceFillObservations(log string, txs []pgrelay.Transaction) resourceAttribution {
	var out resourceAttribution
	problem := func(why string) { out.Problems = append(out.Problems, why) }
	byLabel := map[resourceFillKey][]int{}
	for _, tx := range txs {
		kind := sourceKindOf(tx)
		if kind != "fill" && kind != "run" {
			continue
		}
		op := resourceSourceObservation{Kind: kind, Statements: len(tx.Statements), Closed: !tx.End.IsZero(), Begin: tx.Begin, End: tx.End}
		op.Native = resourceNativeOperation{Conn: tx.Conn, PID: tx.PID, BeginOrdinal: tx.Statements[0].Ordinal, DeclareOrdinal: -1, CloseOrdinal: -1, EndOrdinal: tx.Statements[len(tx.Statements)-1].Ordinal}
		labelled := false
		var portal resourcePortal
		lastMove := -1
		for _, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			if strings.Contains(q, "from audit ") || strings.Contains(q, "from audit as ") {
				op.Selections++
			}
			if strings.HasPrefix(q, "declare ") {
				op.Declares++
				key, ok := resourceProjectionLabel(s.SQL)
				if !ok || labelled && key != op.resourceFillKey {
					problem("source DECLARE has a missing, malformed or conflicting read/fill identity")
				} else {
					op.resourceFillKey, labelled = key, true
				}
				if op.Native.DeclareOrdinal < 0 {
					op.Native.DeclareOrdinal = s.Ordinal
				}
			}
			if op.Native.CloseOrdinal < 0 && (q == "close "+auditFillCursor || q == "close "+auditRunCursor || q == "rollback") {
				op.Native.CloseOrdinal = s.Ordinal
			}
			from, moved, fetched := portal.step(q, s.Rows)
			if moved {
				lastMove = len(op.Moves)
				op.Moves = append(op.Moves, resourceNativeMove{StatementOrdinal: s.Ordinal, From: from, To: portal.at})
			}
			if !fetched {
				continue
			}
			op.Fetches++
			if op.FirstFetchNS == 0 && !s.End.IsZero() {
				op.FirstFetchNS = s.End.Sub(s.Start).Nanoseconds()
			}
			op.NativeRows += s.Rows
			op.MaxRow = max(op.MaxRow, s.MaxRow)
			if s.Rows != len(s.Heads) {
				problem("native FETCH lacks retained identity headers")
			}
			fetch := resourceFetch{ordinal: s.Ordinal, move: lastMove}
			lastMove = -1
			for i, h := range s.Heads {
				head, ok := resourceNativeHeadOf(h)
				if !ok {
					problem("native FETCH has an undecodable row identity")
					continue
				}
				op.Fetched = resourceAppendRow(op.Fetched, head.row)
				if kind == "fill" {
					fetch.rows = append(fetch.rows, resourceFetchedRow{position: from + int64(i) + 1, head: head})
				}
			}
			if kind == "fill" {
				op.answered = append(op.answered, fetch)
			}
		}
		if labelled {
			byLabel[op.resourceFillKey] = append(byLabel[op.resourceFillKey], len(out.Sources))
		}
		out.Sources = append(out.Sources, op)
	}
	// The run's complete selected identities come from the source operation's log, not the rows
	// a FETCH happened to reach.
	for _, line := range recordsWith(log, "audit projection run", nil) {
		read, ok := resourceLogInt(line, "read")
		pid, pidOK := resourceLogInt(line, "backend_pid")
		raw, err := json.Marshal(line["selected_rows"])
		var selected []struct {
			SourceGeneration *[16]byte
			AuditID          *int64
			At               *time.Time
		}
		if err == nil {
			err = json.Unmarshal(raw, &selected)
		}
		if len(selected) == 0 && pid == 0 { // A run that never opened has no source cost.
			continue
		}
		matches := byLabel[resourceFillKey{uint64(read), 0}]
		if !ok || read == 0 || !pidOK || pid > math.MaxUint32 || err != nil || len(selected) == 0 || len(matches) != 1 {
			problem("run membership has no unique native operation")
			continue
		}
		op := &out.Sources[matches[0]]
		if op.Kind != "run" || uint32(pid) != op.Native.PID || op.Joined {
			problem("run membership conflicts with its native operation")
			continue
		}
		for _, member := range selected {
			if member.SourceGeneration == nil || member.AuditID == nil || member.At == nil {
				problem("run membership lacks a complete row identity")
				continue
			}
			id := audit.ProjectionIdentity{SourceGeneration: *member.SourceGeneration, AuditID: *member.AuditID, At: *member.At}
			row := resourceIdentity(id)
			if id.AuditID <= 0 || id.At.Nanosecond()%1000 != 0 || slices.Contains(op.Selected, row) {
				problem("run membership contains an invalid or repeated row identity")
			}
			op.Selected = append(op.Selected, row)
		}
		for _, row := range op.Fetched {
			if !slices.Contains(op.Selected, row) {
				problem("run FETCH answered a row outside its explicit membership")
			}
		}
		op.Joined = true
	}
	seen := map[resourceFillKey]bool{}
	for _, message := range []string{"audit projection fill", "audit projection run fill"} {
		for _, line := range recordsWith(log, message, nil) {
			row, rowOK := resourceLogIdentity(line)
			read, readOK := resourceLogInt(line, "read")
			fill, fillOK := resourceLogInt(line, "fill")
			pid, pidOK := resourceLogInt(line, "backend_pid")
			windows, windowOK := resourceLogInt(line, "window_calls")
			bytes, byteOK := resourceLogInt(line, "bytes")
			done, doneOK := line["done"].(bool)
			success, successOK := line["success"].(bool)
			f := resourceFillObservation{resourceFillKey: resourceFillKey{uint64(read), int(fill)}, Row: row, PID: uint32(pid), Bytes: int(bytes), Windows: int(windows), Done: done, Success: success}
			key := f.resourceFillKey
			if !rowOK || !readOK || read == 0 || !fillOK || fill < 1 || !pidOK || pid > math.MaxUint32 || !windowOK || !byteOK || !doneOK || !successOK || success && windows < 1 || !success && (bytes != 0 || done) || seen[key] {
				problem("caller fill has missing, invalid or repeated join columns")
			}
			seen[key] = true
			if message == "audit projection run fill" {
				run, ok := resourceLogInt(line, "run")
				f.Run = uint64(run)
				key = resourceFillKey{uint64(run), 0}
				if !ok || run == 0 {
					problem("run caller fill lacks its run identity")
				}
			} else {
				statements, ok := resourceLogInt(line, "statements")
				f.Statements = int(statements)
				if !ok {
					problem("caller fill lacks its statement count")
				}
			}
			matches := byLabel[key]
			if len(matches) != 1 {
				problem("caller fill has no unique native operation")
				out.SelectionViolation = out.SelectionViolation || len(matches) > 1
			} else {
				op := &out.Sources[matches[0]]
				valid := f.PID == op.Native.PID
				if f.Run == 0 {
					valid = valid && op.Kind == "fill" && len(op.Fetched) == 1 && op.Fetched[0] == row && !op.Joined
					out.SelectionViolation = out.SelectionViolation || op.Selections != 1 || op.Declares != 1
					valid = valid && op.Statements == f.Statements
					op.Selected, op.Joined = []resourceRowIdentity{row}, true
				} else {
					valid = valid && op.Kind == "run" && op.Joined && slices.Contains(op.Selected, row)
					// An unsuccessful dropped/oversized run row may have no native header yet.
					valid = valid && (!success || slices.Contains(op.Fetched, row))
				}
				if !valid {
					problem("caller fill disagrees with native row, backend, membership or statement count")
				} else {
					native := op.Native
					f.Native = &native
				}
			}
			out.Fills = append(out.Fills, f)
		}
	}
	for _, op := range out.Sources {
		if !op.Joined || !op.Closed {
			problem("source operation lacks a complete log/native join or confirmed end")
		}
	}
	// Log lines can interleave across readers, so fill numbers, not arrival order, assemble reads.
	slices.SortFunc(out.Fills, func(a, b resourceFillObservation) int {
		return cmp.Or(cmp.Compare(a.Read, b.Read), cmp.Compare(a.Fill, b.Fill))
	})
	for _, f := range out.Fills {
		if len(out.Reads) == 0 || out.Reads[len(out.Reads)-1].Read != f.Read {
			out.Reads = append(out.Reads, resourceReadObservation{Row: f.Row, Read: f.Read, Run: f.Run})
		}
		r := &out.Reads[len(out.Reads)-1]
		if r.Row != f.Row || r.Run != f.Run || f.Fill != r.CallerFills+1 || r.Complete || r.Failed {
			problem("read has mixed rows, a fill gap, or fills after completion/failure")
		}
		r.CallerFills++
		r.Windows += f.Windows
		r.Bytes += int64(f.Bytes)
		r.Complete, r.Failed = f.Done && f.Success, !f.Success
	}
	for _, r := range out.Reads {
		if !r.Complete && !r.Failed {
			problem("read lacks a terminal caller fill")
		}
	}
	return out
}

// resourceSameSources compares the completed source set around a broker-log read. Sampler
// transactions can advance independently; they contribute neither source membership nor fills.
func resourceSameSources(before, after []pgrelay.Transaction) bool {
	for i, j := 0, 0; ; i, j = i+1, j+1 {
		for i < len(before) && !resourceIsSource(before[i]) {
			i++
		}
		for j < len(after) && !resourceIsSource(after[j]) {
			j++
		}
		if i == len(before) || j == len(after) {
			return i == len(before) && j == len(after)
		}
		a, b := before[i], after[j]
		if a.Conn != b.Conn || a.PID != b.PID || a.Begin != b.Begin || a.End != b.End || len(a.Statements) != len(b.Statements) {
			return false
		}
		for k, s := range a.Statements {
			other := b.Statements[k]
			if s.Ordinal != other.Ordinal || s.End != other.End || s.Ready != other.Ready {
				return false
			}
		}
	}
}

// resourceSnapshotReady also waits for a source BEGIN whose DECLARE is still inside a copied
// hook. pgrelay appends that DECLARE after the hook returns, so sourceKindOf cannot name it yet.
func resourceSnapshotReady(txs []pgrelay.Transaction) bool {
	if resourceOpenSources(txs) != 0 {
		return false
	}
	for _, tx := range txs {
		if tx.End.IsZero() && len(tx.Statements) > 0 && sourceSQL(tx.Statements[0].SQL) == runSQLBegin {
			return false
		}
	}
	return true
}

// resourceQuietSnapshot reads relay's transactions and its broker's log, through readLog, as one
// source snapshot: it polls until no source is open or still declaring, reads the log, and keeps
// that read only when the completed source set around it stayed the same. quiet is false when
// deadline passed first; the log is then read once more, after the last transaction snapshot.
func resourceQuietSnapshot(relay *pgrelay.Relay, readLog func() string, deadline time.Time) (txs []pgrelay.Transaction, log string, quiet bool) {
	quiet = testwait.Holds(time.Until(deadline), 100*time.Millisecond, func() bool {
		txs = relay.Transactions()
		if !resourceSnapshotReady(txs) {
			return false
		}
		log = readLog()
		after := relay.Transactions()
		// A round that starts during the reads must not put a later source's log in an earlier
		// transaction snapshot. The next poll reads the completed source set together.
		return resourceSnapshotReady(after) && resourceSameSources(txs, after)
	})
	if !quiet {
		log = readLog()
	}
	return txs, log, quiet
}

func resourceSnapshotAttribution(log string, txs []pgrelay.Transaction, quiet bool) resourceAttribution {
	a := resourceFillObservations(log, txs)
	if !quiet {
		a.Problems = append(a.Problems, "source snapshot did not reach quiescence before the measurement deadline")
	}
	return a
}

func (a resourceAttribution) selectionStatus() (auditStatus, string) {
	if a.SelectionViolation {
		return auditFail, "observed multiple native selections for a caller fill"
	}
	if len(a.Problems) > 0 || len(a.Fills) == 0 {
		return auditUnknown, "missing or ambiguous row/read/fill/native association"
	}
	return auditPass, ""
}

// resourceBackendRow is one row's costs within the complete measurement scope.
type resourceBackendRow struct {
	Row            resourceRowIdentity `json:"row"`
	Operations     []int               `json:"operation_serials"`
	Shared         []int               `json:"shared_operation_serials,omitempty"`
	Attribution    string              `json:"attribution"`
	TemporaryBytes int64               `json:"cumulative_temporary_bytes"`
	MemoryContexts int64               `json:"sum_memory_context_observations"`
	MaxRSSDelta    int64               `json:"max_operation_rss_delta_kib"`
	AnonPeak       int64               `json:"max_operation_rss_anon_kib"`
	SharedPeak     int64               `json:"max_operation_rss_shmem_kib"`
	NativeRows     int                 `json:"native_rows_including_full_shared_runs"`
	Statements     int                 `json:"source_statements_including_full_shared_runs"`
}

// resourceMeasurementBoundary bounds the backend hook's window by connection ordinals.
// Before excludes the recorded prefix at registration. Through includes statements that started
// by the cut, including statements recorded after the hook stopped. A gap at either end therefore
// requires backend coverage; a source declared after the cut does not.
type resourceMeasurementBoundary struct {
	Before  map[int]int
	Through map[int]int
	CutAt   time.Time
}

func resourceBackendBoundary(statements []pgrelay.Statement) resourceMeasurementBoundary {
	boundary := resourceMeasurementBoundary{Before: map[int]int{}}
	for _, s := range statements {
		if last, exists := boundary.Before[s.Conn]; !exists || s.Ordinal > last {
			boundary.Before[s.Conn] = s.Ordinal
		}
	}
	return boundary
}

// finish reads the completed relay snapshot, not the momentary statement list at the cut:
// pgrelay records a statement after calling its copied hooks outside the relay lock. Through is
// each connection's last statement that started by CutAt, which the cut sets.
func (b *resourceMeasurementBoundary) finish(txs []pgrelay.Transaction) {
	b.Through = map[int]int{}
	for _, tx := range txs {
		for _, s := range tx.Statements {
			if s.Start.After(b.CutAt) {
				continue
			}
			if last, exists := b.Through[s.Conn]; !exists || s.Ordinal > last {
				b.Through[s.Conn] = s.Ordinal
			}
		}
	}
}

func (b resourceMeasurementBoundary) includes(source resourceSourceObservation) bool {
	ordinal := source.Native.DeclareOrdinal
	if ordinal < 0 {
		ordinal = source.Native.BeginOrdinal
	}
	last, exists := b.Before[source.Native.Conn]
	if exists && ordinal <= last {
		return false
	}
	if b.Through == nil {
		return true
	}
	last, exists = b.Through[source.Native.Conn]
	return exists && ordinal <= last
}

func resourceBackendSource(op backendOperation, sources []resourceSourceObservation) (resourceSourceObservation, int) {
	var source resourceSourceObservation
	matches := 0
	for _, s := range sources {
		if op.matchesSource(s.Native) {
			source = s
			matches++
		}
	}
	return source, matches
}

// resourceBackendAttribution adds row costs without changing or dividing any operation metric.
// Every member receives the full shared run cost, including a row prefetched then dropped.
// The row totals overlap and must never be summed to obtain the database total.
func resourceBackendAttribution(operations []backendOperation, a resourceAttribution, boundary resourceMeasurementBoundary) ([]backendOperation, []resourceBackendRow, error) {
	if len(a.Problems) > 0 {
		return nil, nil, fmt.Errorf("row/read/fill attribution is incomplete: %s", a.Problems[0])
	}
	if boundary.Before == nil {
		return nil, nil, fmt.Errorf("backend measurement boundary is missing")
	}
	rowScope := map[resourceRowIdentity]uint8{}
	for _, source := range a.Sources {
		scope := uint8(1)
		if boundary.includes(source) {
			scope = 2
		}
		for _, row := range source.Selected {
			rowScope[row] |= scope
			if rowScope[row] == 3 {
				return nil, nil, fmt.Errorf("row %d has sources on both sides of the measurement boundary", row.AuditID)
			}
		}
	}
	operations = slices.Clone(operations)
	seen := map[resourceNativeOperation]bool{}
	var rows []resourceBackendRow
	for i := range operations {
		op := &operations[i]
		source, matches := resourceBackendSource(*op, a.Sources)
		if matches != 1 || !boundary.includes(source) || source.Native.DeclareOrdinal < 0 || !source.Joined || len(source.Selected) == 0 || op.CloseOrdinal != source.Native.CloseOrdinal {
			return nil, nil, fmt.Errorf("backend operation %d has no unique native row membership", op.Serial)
		}
		if seen[source.Native] {
			return nil, nil, fmt.Errorf("backend operation %d repeats a native operation", op.Serial)
		}
		seen[source.Native] = true
		op.Read, op.Fill, op.Kind, op.Rows, op.Fetched = source.Read, source.Fill, source.Kind, source.Selected, source.Fetched
		for _, row := range source.Selected {
			index := slices.IndexFunc(rows, func(r resourceBackendRow) bool { return r.Row == row })
			if index < 0 {
				index = len(rows)
				rows = append(rows, resourceBackendRow{Row: row, Attribution: "EXCLUSIVE"})
			}
			r := &rows[index]
			r.Operations = append(r.Operations, op.Serial)
			if source.Kind == "run" {
				r.Attribution = "SHARED"
				r.Shared = append(r.Shared, op.Serial)
			}
			r.TemporaryBytes += op.TemporaryBytes
			r.MemoryContexts += op.MemoryContexts
			r.MaxRSSDelta = max(r.MaxRSSDelta, op.VmHWM-op.BaselineRSS)
			r.AnonPeak, r.SharedPeak = max(r.AnonPeak, op.AnonPeak), max(r.SharedPeak, op.SharedPeak)
			r.NativeRows += source.NativeRows
			r.Statements += source.Statements
		}
	}
	for _, source := range a.Sources {
		if boundary.includes(source) && !seen[source.Native] {
			return nil, nil, fmt.Errorf("measured native source on connection %d DECLARE ordinal %d has no backend operation", source.Native.Conn, source.Native.DeclareOrdinal)
		}
	}
	return operations, rows, nil
}

// resourceBackendLogInterval reports overlap and containment of a log's precision interval.
func resourceBackendLogInterval(at, begin, end time.Time) (overlaps, contained bool) {
	logEnd := at.Add(time.Millisecond)
	return logEnd.After(begin) && !at.After(end), !at.Before(begin) && !logEnd.After(end)
}

// resourceBackendLogOutside searches the unmeasured sources outside the measurement window that
// could own l: those on l's PID that the boundary does not include and no measured operation
// matches. Any of them with a zero begin or end, or with a zero l.At, is an error. outside counts
// those whose interval overlaps l's precision interval. excluded is true when the last of them is
// closed, joined and declared, contains the whole precision interval, and the boundary has its
// registration prefix; the caller excludes l only when outside is 1.
func resourceBackendLogOutside(l auditPGLog, operations []backendOperation, sources []resourceSourceObservation, boundary resourceMeasurementBoundary) (outside int, excluded bool, err error) {
	for _, source := range sources {
		// In-window sources without an operation are rejected by the coverage join below.
		if source.Native.PID != l.PID || boundary.includes(source) || slices.ContainsFunc(operations, func(op backendOperation) bool {
			return op.matchesSource(source.Native)
		}) {
			continue
		}
		if source.Begin.IsZero() || source.End.IsZero() || l.At.IsZero() {
			return 0, false, fmt.Errorf("backend resource log lacks a unique bounded native operation")
		}
		if overlaps, contained := resourceBackendLogInterval(l.At, source.Begin, source.End); overlaps {
			outside++
			excluded = boundary.Before != nil && source.Closed && source.Joined &&
				source.Native.DeclareOrdinal >= 0 && contained
		}
	}
	return outside, excluded, nil
}

// PostgreSQL resource timestamps have millisecond precision. Match their whole precision
// interval against the measured DECLARE start and the joined native transaction's end.
// Adjacent/overlapping candidates are unknown, never the latest PID timestamp by guess. An
// unmeasured source can exclude a log only when it uniquely contains the whole precision interval
// and the native boundary proves that source is outside the measurement window.
func resourceBackendLogCosts(operations []backendOperation, sources []resourceSourceObservation, boundary resourceMeasurementBoundary, logs []auditPGLog) error {
	costed := slices.Clone(operations)
	for _, l := range logs {
		chosen, candidates, owned := -1, 0, false
		for i, op := range operations {
			if op.PID != l.PID {
				continue
			}
			owned = true
			source, matches := resourceBackendSource(op, sources)
			end := source.End
			if matches != 1 || end.IsZero() || op.Begin.IsZero() || l.At.IsZero() {
				return fmt.Errorf("backend resource log lacks a unique bounded native operation")
			}
			if overlaps, _ := resourceBackendLogInterval(l.At, op.Begin, end); overlaps {
				chosen, candidates = i, candidates+1
			}
		}
		if !owned {
			continue
		}
		outside, excluded, err := resourceBackendLogOutside(l, operations, sources, boundary)
		if err != nil {
			return err
		}
		if candidates == 0 && outside == 1 && excluded {
			continue
		}
		if candidates != 1 || outside != 0 {
			return fmt.Errorf("backend resource log has %d operation candidates at its timestamp precision", candidates)
		}
		if l.Kind == "temp" {
			costed[chosen].TemporaryBytes += l.Bytes
		} else {
			costed[chosen].MemoryContexts = max(costed[chosen].MemoryContexts, l.Bytes)
		}
	}
	copy(operations, costed)
	return nil
}

func resourceBackendUnknown(measured []backendOperation, boundary resourceMeasurementBoundary) map[string]any {
	return map[string]any{"operations": measured, "measurement_boundary": boundary.Before, "measurement_boundary_through": boundary.Through, "measurement_cut_at": boundary.CutAt, "row_attribution": "UNKNOWN"}
}

// resourceBackendReport keeps costs and joins private until every operation and source is
// accounted for. An error publishes the measured operations without either enrichment.
func resourceBackendReport(measured []backendOperation, attribution resourceAttribution, boundary resourceMeasurementBoundary, logs []auditPGLog) (map[string]any, error) {
	unknown := func(err error) (map[string]any, error) {
		return resourceBackendUnknown(measured, boundary), err
	}
	operations := slices.Clone(measured)
	if err := resourceBackendLogCosts(operations, attribution.Sources, boundary, logs); err != nil {
		return unknown(err)
	}
	if len(operations) == 0 {
		return unknown(fmt.Errorf("no source backend operation was measured"))
	}
	var cumulativeTemp int64
	for _, op := range operations {
		if !op.ResetOK || op.End.IsZero() || op.MemoryContexts == 0 {
			return unknown(fmt.Errorf("backend %d operation %d lacks reset, end or memory-context observation", op.PID, op.Serial))
		}
		cumulativeTemp += op.TemporaryBytes
	}
	joined, rows, err := resourceBackendAttribution(operations, attribution, boundary)
	if err != nil {
		return unknown(err)
	}
	return map[string]any{"operations": joined, "measurement_boundary": boundary.Before, "measurement_boundary_through": boundary.Through, "measurement_cut_at": boundary.CutAt, "rows": rows, "cumulative_backend_temp_bytes": cumulativeTemp}, nil
}
