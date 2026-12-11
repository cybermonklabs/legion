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
)

const (
	resourcePostgresEpochMicros int64 = 946_684_800_000_000
	resourceMeasuredScalarBytes int64 = 8_388_641
)

// These are the safe join columns of the existing fill logs and relay records. Neither
// SQL, parameters nor native payloads are retained in the attribution evidence.
type resourceRowIdentity struct {
	Generation string `json:"generation"`
	At         string `json:"at"`
	AuditID    int64  `json:"audit_id"`
}

func resourceIdentity(id audit.ProjectionIdentity) resourceRowIdentity {
	return resourceRowIdentity{audit.SourceGeneration(id.SourceGeneration).String(), id.At.UTC().Format(time.RFC3339Nano), id.AuditID}
}

func resourceNativeIdentity(c [][]byte) (resourceRowIdentity, bool) {
	if len(c) < 4 || len(c[0]) != 16 || len(c[1]) != 8 || len(c[2]) != 8 || len(c[3]) != 2 {
		return resourceRowIdentity{}, false
	}
	var generation [16]byte
	copy(generation[:], c[0])
	micros := int64(binary.BigEndian.Uint64(c[1]))
	// Reject timestamptz infinities and overflow before translating PostgreSQL's epoch.
	if micros > math.MaxInt64-resourcePostgresEpochMicros || micros == math.MinInt64 {
		return resourceRowIdentity{}, false
	}
	id := audit.ProjectionIdentity{SourceGeneration: generation, AuditID: int64(binary.BigEndian.Uint64(c[2])), At: time.UnixMicro(micros + resourcePostgresEpochMicros)}
	return resourceIdentity(id), id.AuditID > 0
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
		position := int64(0)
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
			if strings.HasPrefix(q, "move absolute ") {
				if target, ok := exportAbsolute(q, "move absolute ", " in "+auditFillCursor); ok {
					op.Moves = append(op.Moves, resourceNativeMove{StatementOrdinal: s.Ordinal, From: position, To: target})
					position = target
				}
			}
			if !strings.HasPrefix(q, "fetch ") || !auditProjectionSQL(q) {
				continue
			}
			op.Fetches++
			if op.FirstFetchNS == 0 && !s.End.IsZero() {
				op.FirstFetchNS = s.End.Sub(s.Start).Nanoseconds()
			}
			if q == "fetch absolute 1 from "+auditFillCursor {
				position = 0
			}
			position += int64(s.Rows)
			op.NativeRows += s.Rows
			op.MaxRow = max(op.MaxRow, s.MaxRow)
			if s.Rows != len(s.Heads) {
				problem("native FETCH lacks retained identity headers")
			}
			for _, h := range s.Heads {
				columns, _ := projectionPrefixColumns(h)
				row, ok := resourceNativeIdentity(columns)
				if !ok {
					problem("native FETCH has an undecodable row identity")
					continue
				}
				op.Fetched = resourceAppendRow(op.Fetched, row)
			}
		}
		if labelled {
			byLabel[op.resourceFillKey] = append(byLabel[op.resourceFillKey], len(out.Sources))
		}
		out.Sources = append(out.Sources, op)
	}
	// The run's complete selected identities come from the existing source operation's log,
	// not its first/last id range and not the rows a FETCH happened to reach.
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

// resourceMeasurementBoundary is the last recorded statement ordinal on each connection
// immediately before the backend hook registers. New connections have no excluded prefix.
// A registration-gap statement remains in scope and makes missing coverage UNKNOWN.
type resourceMeasurementBoundary map[int]int

func resourceBackendBoundary(statements []pgrelay.Statement) resourceMeasurementBoundary {
	boundary := resourceMeasurementBoundary{}
	for _, s := range statements {
		if last, exists := boundary[s.Conn]; !exists || s.Ordinal > last {
			boundary[s.Conn] = s.Ordinal
		}
	}
	return boundary
}

func (b resourceMeasurementBoundary) includes(source resourceSourceObservation) bool {
	ordinal := source.Native.DeclareOrdinal
	if ordinal < 0 {
		ordinal = source.Native.BeginOrdinal
	}
	last, exists := b[source.Native.Conn]
	return !exists || ordinal > last
}

func resourceBackendSource(op backendOperation, sources []resourceSourceObservation) (resourceSourceObservation, int) {
	var source resourceSourceObservation
	matches := 0
	for _, s := range sources {
		if s.Native.Conn == op.Conn && s.Native.PID == op.PID && s.Native.DeclareOrdinal == op.DeclareOrdinal {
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
		return operations, nil, fmt.Errorf("row/read/fill attribution is incomplete: %s", a.Problems[0])
	}
	if boundary == nil {
		return operations, nil, fmt.Errorf("backend measurement boundary is missing")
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
				return operations, nil, fmt.Errorf("row %d has sources on both sides of the measurement boundary", row.AuditID)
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
			return operations, nil, fmt.Errorf("backend operation %d has no unique native row membership", op.Serial)
		}
		if seen[source.Native] {
			return operations, nil, fmt.Errorf("backend operation %d repeats a native operation", op.Serial)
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
			return operations, nil, fmt.Errorf("measured native source on connection %d DECLARE ordinal %d has no backend operation", source.Native.Conn, source.Native.DeclareOrdinal)
		}
	}
	return operations, rows, nil
}

// PostgreSQL resource timestamps have millisecond precision. Match their whole precision
// interval against the measured DECLARE start and the joined native transaction's end.
// Adjacent/overlapping candidates are unknown, never the latest PID timestamp by guess.
func resourceBackendLogCosts(operations []backendOperation, sources []resourceSourceObservation, logs []auditPGLog) error {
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
			logEnd := l.At.Add(time.Millisecond)
			if logEnd.After(op.Begin) && !l.At.After(end) {
				chosen, candidates = i, candidates+1
			}
		}
		if !owned {
			continue
		}
		if candidates != 1 {
			return fmt.Errorf("backend resource log has %d operation candidates at its timestamp precision", candidates)
		}
		if l.Kind == "temp" {
			operations[chosen].TemporaryBytes += l.Bytes
		} else {
			operations[chosen].MemoryContexts = max(operations[chosen].MemoryContexts, l.Bytes)
		}
	}
	return nil
}
