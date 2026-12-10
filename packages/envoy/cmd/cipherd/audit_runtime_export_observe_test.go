//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/gcstest"
)

// These structures read the documented wire forms independently of Archive's
// decoder. They do not confirm a row from a manifest or metadata alone.
type exportIndexRecord struct {
	Form     string          `json:"form"`
	Position string          `json:"cursor"`
	Bytes    string          `json:"bytes"`
	SHA256   string          `json:"sha256"`
	Row      json.RawMessage `json:"row"`
}
type exportArchived struct {
	Cursor audit.Cursor
	Index  string
	Record exportIndexRecord
	// Line is the record's stored NDJSON line length, its newline excluded.
	Line int
}
type exportManifest struct {
	Format        string `json:"format"`
	Version       uint32 `json:"projection_version"`
	Generation    string `json:"source_generation"`
	ID            int64  `json:"audit_id"`
	Cursor        string `json:"cursor"`
	Prefix        string `json:"prefix"`
	FragmentBytes int    `json:"fragment_bytes"`
	Fragments     int    `json:"fragments"`
	Bytes         int64  `json:"bytes"`
	SHA256        string `json:"sha256"`
}

func exportRowPrefix(c audit.Cursor) string {
	return fmt.Sprintf("audit/v1/rows/%s/%d/1/", c.Generation.String(), c.AuditID)
}
func exportManifestKey(c audit.Cursor) string { return exportRowPrefix(c) + "manifest.json" }
func exportPartKey(c audit.Cursor, i int) string {
	return exportRowPrefix(c) + "part-" + strconv.Itoa(i)
}

func exportRecords(t *testing.T, s *exportStorage) []exportArchived {
	t.Helper()
	keys := s.indexKeys()
	sort.Strings(keys)
	var result []exportArchived
	for _, key := range keys {
		o, held := s.gcs.Inspect(key)
		if !held {
			continue
		}
		generation, err := audit.ParseSourceGeneration(o.Metadata["source_generation"])
		if err != nil {
			continue
		} // Malformed seeded objects are judged through the real CLI.
		for _, line := range bytes.Split(bytes.TrimSuffix(o.Body, []byte{'\n'}), []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			var record exportIndexRecord
			if json.Unmarshal(line, &record) != nil {
				continue
			}
			cursor, err := audit.ParseCursor(generation, record.Position)
			if err != nil {
				continue
			}
			result = append(result, exportArchived{Cursor: cursor, Index: key, Record: record, Line: len(line)})
		}
	}
	return result
}
func exportOccurrences(rows []exportArchived, c audit.Cursor) int {
	n := 0
	for _, row := range rows {
		if row.Cursor.Generation == c.Generation && row.Cursor.AuditID == c.AuditID {
			n++
		}
	}
	return n
}
func exportAllOnce(rows []exportArchived, expected []audit.Cursor) bool {
	type identity struct {
		generation audit.SourceGeneration
		id         int64
	}
	counts := make(map[identity]int, len(rows))
	for _, row := range rows {
		counts[identity{row.Cursor.Generation, row.Cursor.AuditID}]++
	}
	for _, c := range expected {
		if counts[identity{c.Generation, c.AuditID}] != 1 {
			return false
		}
	}
	return true
}
func exportFind(rows []exportArchived, c audit.Cursor) (exportArchived, bool) {
	for _, row := range rows {
		if row.Cursor.Generation == c.Generation && row.Cursor.AuditID == c.AuditID {
			return row, true
		}
	}
	return exportArchived{}, false
}

// exportIndexObject is an index object as its metadata names it: its key, its start_cursor,
// end_cursor and rows metadata, and whether a storage call of the run it is read for created it.
type exportIndexObject struct {
	Key, Start, End, Rows string
	CreatedInRun          bool
}

// exportIndexObjects finds index objects by metadata, never by key: each one, in key order, whose
// source_generation metadata is g and whose field metadata is value, with CreatedInRun set when a
// storage call since the sinceCall'th created it.
func exportIndexObjects(s *exportStorage, sinceCall int, g audit.SourceGeneration, field, value string) []exportIndexObject {
	keys := s.indexKeys()
	sort.Strings(keys)
	var found []exportIndexObject
	for _, key := range keys {
		o, held := s.gcs.Inspect(key)
		if !held || o.Metadata["source_generation"] != g.String() || o.Metadata[field] != value {
			continue
		}
		found = append(found, exportIndexObject{Key: key, Start: o.Metadata["start_cursor"], End: o.Metadata["end_cursor"], Rows: o.Metadata["rows"], CreatedInRun: exportCreated(s, sinceCall, key)})
	}
	return found
}

// exportCreated reports whether a storage call since the sinceCall'th created key.
func exportCreated(s *exportStorage, sinceCall int, key string) bool {
	return slices.ContainsFunc(s.callsSince(sinceCall), func(call exportStorageCall) bool { return call.Created && call.Key == key })
}

// exportHeldBatch is the batch that starts at a saved cursor, bound by its index object's
// metadata and content, never by its key.
type exportHeldBatch struct {
	// Objects is how many index objects of the cursor's generation start at the cursor.
	Objects int
	// exportIndexObject is the one such object, when Objects is 1.
	exportIndexObject
	// RecordsAreRows reports whether that object's records are the rows asked for, in order.
	RecordsAreRows bool
}

// exportBatchFrom reads the batch that starts at start: the index objects whose source_generation
// and start_cursor metadata are start's, and, when there is one, its metadata, whether a storage
// call since the sinceCall'th created it, and whether its records are rows, in order, by
// Cursor.Compare.
func exportBatchFrom(t *testing.T, s *exportStorage, sinceCall int, start audit.Cursor, rows []audit.Cursor) exportHeldBatch {
	t.Helper()
	objects := exportIndexObjects(s, sinceCall, start.Generation, "start_cursor", start.Position())
	b := exportHeldBatch{Objects: len(objects)}
	if len(objects) != 1 {
		return b
	}
	b.exportIndexObject = objects[0]
	var records []audit.Cursor
	for _, row := range exportRecords(t, s) {
		if row.Index == b.Key {
			records = append(records, row.Cursor)
		}
	}
	b.RecordsAreRows = slices.EqualFunc(records, rows, func(a, c audit.Cursor) bool { return a.Compare(c) == 0 })
	return b
}

// Held reports whether b is the batch of rows this run created: the one index object that starts
// at the saved cursor, ending at rows' last row, holding rows and nothing else, and created by the
// run, not an earlier object the run only adopted.
func (b exportHeldBatch) Held(rows []audit.Cursor) bool {
	return b.Objects == 1 && b.End == rows[len(rows)-1].Position() && b.RecordsAreRows && b.CreatedInRun
}
func exportCreatedCount(s *exportStorage) int {
	n := 0
	for _, call := range s.callsSince(0) {
		if call.Created {
			n++
		}
	}
	return n
}

func exportObjectBounds(s *exportStorage) (bool, map[string]any) {
	ok := true
	indices, parts, manifests, maxBytes, maxRows := 0, 0, 0, 0, 0
	for key, o := range s.inventory() {
		maxBytes = max(maxBytes, len(o.Body))
		if len(o.Body) > 8<<20 {
			ok = false
		}
		switch {
		case strings.HasSuffix(key, ".ndjson"):
			indices++
			rows := bytes.Count(o.Body, []byte{'\n'})
			maxRows = max(maxRows, rows)
			ok = ok && rows > 0 && rows <= 10_000
		case strings.HasSuffix(key, "manifest.json"):
			manifests++
			ok = ok && len(o.Body) <= 512
		case strings.Contains(key, "/part-"):
			parts++
			ok = ok && len(o.Body) <= 4<<20
		}
	}
	return ok, map[string]any{"indexes": indices, "parts": parts, "manifests": manifests, "max_object_bytes": maxBytes, "max_index_rows": maxRows}
}

func exportReadRecord(s *exportStorage, row exportArchived, w io.Writer) error {
	if row.Record.Form == "inline" {
		_, err := w.Write(row.Record.Row)
		return err
	}
	if row.Record.Form != "manifest" {
		return fmt.Errorf("unknown record form")
	}
	_, data, held := s.gcs.Object(exportManifestKey(row.Cursor))
	if !held {
		return fmt.Errorf("missing manifest")
	}
	var m exportManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("invalid manifest")
	}
	if m.FragmentBytes != 4<<20 || m.Fragments < 1 || m.Fragments > 1_000_000 || m.Prefix != exportRowPrefix(row.Cursor) {
		return fmt.Errorf("invalid fragment recipe")
	}
	var total int64
	hash := sha256.New()
	sink := io.MultiWriter(w, hash)
	for i := range m.Fragments {
		_, part, held := s.gcs.Object(m.Prefix + "part-" + strconv.Itoa(i))
		if !held {
			return fmt.Errorf("missing fragment")
		}
		want := int64(m.FragmentBytes)
		if i == m.Fragments-1 {
			want = m.Bytes - total
		}
		if int64(len(part)) != want {
			return fmt.Errorf("fragment length")
		}
		if _, err := sink.Write(part); err != nil {
			return err
		}
		total += int64(len(part))
	}
	if total != m.Bytes || hex.EncodeToString(hash.Sum(nil)) != m.SHA256 {
		return fmt.Errorf("whole-row digest")
	}
	return nil
}

type exportEqualWriter struct {
	reference io.Reader
	bytes     int64
	equal     bool
	scratch   []byte
}

func (w *exportEqualWriter) Write(p []byte) (int, error) {
	if w.scratch == nil {
		w.scratch = make([]byte, 32<<10)
		w.equal = true
	}
	for at := 0; at < len(p); {
		n := min(len(w.scratch), len(p)-at)
		got, err := io.ReadFull(w.reference, w.scratch[:n])
		if err != nil || got != n || !bytes.Equal(p[at:at+n], w.scratch[:got]) {
			w.equal = false
		}
		at += n
	}
	w.bytes += int64(len(p))
	return len(p), nil
}
func exportCompareFixture(t *testing.T, s *exportStorage, row exportArchived, f auditFixture, p auditPublished) (bool, int64) {
	t.Helper()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() { err := f.writeReference(writer, p); _ = writer.CloseWithError(err); done <- err }()
	compare := &exportEqualWriter{reference: reader}
	err := exportReadRecord(s, row, compare)
	var extra [1]byte
	n, end := reader.Read(extra[:])
	_ = reader.Close()
	refErr := <-done
	return err == nil && refErr == nil && compare.equal && n == 0 && end == io.EOF, compare.bytes
}

func (r *exportRig) verify(row exportArchived, contained bool) (int, []byte) {
	args := []string{"audit-export", "verify", "--bucket", "audit-runtime", "--index", row.Index, "--row-id", strconv.FormatInt(row.Cursor.AuditID, 10)}
	env := []string{"BROKER_SECRETS_STORE=memory", "BROKER_AUDIT_TEST_GCS_URL=" + r.storage.server.URL}
	if contained {
		got := runContained(r.t, containedOptions{Binary: r.x.in.broker, Env: env, Args: args, Name: "export-verify"})
		return got.Exit, []byte(got.Output)
	}
	code, out, _ := exportCommand(r.t, r.x.in.broker, env, args...)
	return code, out
}
func exportWitnessMatches(output []byte, row exportArchived, reference auditReference) bool {
	lines := bytes.Split(bytes.TrimSpace(output), []byte{'\n'})
	if len(lines) != 2 || !bytes.HasPrefix(lines[1], []byte("PASS: 1 logical rows")) {
		return false
	}
	var w struct {
		Generation string `json:"source_generation"`
		ID         int64  `json:"audit_id"`
		Bytes      int64  `json:"bytes"`
		SHA        string `json:"sha256"`
		At         string `json:"at"`
		Version    uint32 `json:"projection_version"`
		Form       string `json:"form"`
	}
	if json.Unmarshal(lines[0], &w) != nil {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, w.At)
	return err == nil && w.Generation == row.Cursor.Generation.String() && w.ID == row.Cursor.AuditID && w.Bytes == reference.Bytes && w.SHA == hex.EncodeToString(reference.SHA256[:]) && w.Version == 1 && (w.Form == "fragmented" || w.Form == "inline")
}
func exportNoWitness(output []byte) bool {
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte(`{"source_generation":`)) {
			return false
		}
	}
	return true
}

// Seed edits keep the actual original object's framing/checksums except for
// the one property under test. GCS regenerates its transport checksums itself.
func exportSeedIndex(s *exportStorage, key string, o gcstest.StoredObject, seed string) {
	metadata := maps.Clone(o.Metadata)
	body := append([]byte(nil), o.Body...)
	switch seed {
	case "export-wrong-generation":
		metadata["source_generation"] = exportFresh()
	case "export-wrong-start":
		metadata["start_cursor"] = "x-00000000000000000001-0000000000000000001"
	case "export-missing-local-row":
		lines := bytes.Split(bytes.TrimSuffix(body, []byte{'\n'}), []byte{'\n'})
		if len(lines) > 2 {
			lines = append(lines[:1], lines[2:]...)
			body = append(bytes.Join(lines, []byte{'\n'}), '\n')
			metadata["rows"] = strconv.Itoa(len(lines))
			metadata["sha256"] = exportDigest(body)
		}
	case "export-unsupported-version":
		metadata["projection_version"] = "4294967295"
	case "export-malformed-record":
		body = []byte("{\n")
		metadata["sha256"] = exportDigest(body)
	case "export-bad-digest":
		metadata["sha256"] = strings.Repeat("0", 64)
	case "export-bad-count":
		metadata["rows"] = "9999"
	case "export-conflicting-projection":
		lines := bytes.Split(bytes.TrimSuffix(body, []byte{'\n'}), []byte{'\n'})
		if len(lines) > 0 {
			var record exportIndexRecord
			if json.Unmarshal(lines[0], &record) == nil {
				record.Row = bytes.Replace(record.Row, []byte("older-candidate-"), []byte("other-candidate-"), 1)
				record.SHA256 = exportDigest(record.Row)
				lines[0], _ = json.Marshal(record)
				body = append(bytes.Join(lines, []byte{'\n'}), '\n')
				metadata["sha256"] = exportDigest(body)
			}
		}
	}
	s.seed(key, gcstest.Seed{ContentType: o.ContentType, Body: body, Metadata: metadata})
}

// exportDrainCounts is what one drain's source work shows, path by path: the confirmed batches'
// own counters, summed (caller fills, pure Window calls, discovery keyset reads, runs, the rows
// runs served and the rows that left them, and per-row fill selections); the runs' own lines and
// the rows that left them; the per-row fills of the rows named above the run bound; and the
// DECLAREs every relay saw of each portal, one selection each. It holds counts only.
type exportDrainCounts struct {
	Batches   int  `json:"batches"`
	Fills     int  `json:"source_fills"`
	Windows   int  `json:"window_calls"`
	Discovery int  `json:"discovery_reads"`
	Runs      int  `json:"runs"`
	RunRows   int  `json:"run_rows"`
	RunLeft   int  `json:"run_rows_left"`
	PerRow    int  `json:"per_row_selections"`
	Observed  bool `json:"counters_observed"`
	RunLines  int  `json:"run_lines"`
	// LeftRows is how many distinct rows left a run, LeftBelowBound how many of them decode to at
	// most the run bound, which no row that leaves a run may.
	LeftRows       int `json:"rows_that_left_a_run"`
	LeftBelowBound int `json:"rows_that_left_within_the_bound"`
	AboveLeft      int `json:"named_above_bound_rows_that_left"`
	AbovePerRow    int `json:"named_above_bound_rows_per_row_filled"`
	RunDeclares    int `json:"run_declares"`
	PerRowDeclares int `json:"per_row_declares"`
}

// exportRunRowBytes is the run bound, the store's auditProjectionRunRowBytes: a row whose decoded
// source, a span record of exportRunSpanBytes for each span and every payload byte, is above it
// leaves its run for the per-row fill.
const exportRunRowBytes = 256 << 10

// exportRunSpanBytes is what one buffered span's record costs a run (auditProjectionRunSpanBytes).
var exportRunSpanBytes = int64(unsafe.Sizeof(audit.ProjectionSpan{}))

// exportDecodedRunBytes is the decoded source of the audit row at generation and id as a run
// bounds it, read from the native helper: a span record for each span row and every payload byte.
func exportDecodedRunBytes(ctx context.Context, db *pgx.Conn, generation string, id int64) (int64, error) {
	var spans, payload int64
	err := db.QueryRow(ctx, `select count(*), coalesce(sum(octet_length(p.data)), 0)::bigint
		from audit a cross join lateral audit_projection_spans_v1(a.xact_id, a.kind, a.enrollment_id, a.request_id, a.grant_id, a.actor, a.detail, a.facts) p
		where a.source_generation = $1::uuid and a.id = $2 and p.record_kind = 1`, generation, id).Scan(&spans, &payload)
	return spans*exportRunSpanBytes + payload, err
}

// exportDrainOperations counts a drain from its brokers' batch-confirmed lines, their "audit
// projection run" and "audit projection fill" lines, and the SQL of every statement its relays
// saw. above names the audit ids of rows above the run bound, each of which must leave a run for
// the per-row fill; decoded answers the decoded run bytes of a row that left a run. Observed is
// true only when every batch line carried each counter.
func exportDrainOperations(batches, runs, fills []map[string]any, statements []string, above map[int64]bool, decoded func(generation string, id int64) int64) exportDrainCounts {
	c := exportDrainCounts{Batches: len(batches), Observed: len(batches) > 0, RunLines: len(runs)}
	for _, line := range batches {
		for _, field := range []struct {
			name string
			sum  *int
		}{{"source_fills", &c.Fills}, {"window_calls", &c.Windows}, {"discovery_reads", &c.Discovery}, {"runs", &c.Runs}, {"run_rows", &c.RunRows}, {"run_rows_left", &c.RunLeft}, {"per_row_selections", &c.PerRow}} {
			n, ok := line[field.name].(float64)
			c.Observed = c.Observed && ok
			*field.sum += int(n)
		}
	}
	// A run ends at the first row that leaves it, and its line names that row last.
	left, filled := map[int64]bool{}, map[int64]bool{}
	for _, line := range runs {
		n, _ := line["rows_left"].(float64)
		id, _ := line["last_audit_id"].(float64)
		generation, _ := line["generation"].(string)
		if n == 0 || left[int64(id)] {
			continue
		}
		left[int64(id)] = true
		if decoded(generation, int64(id)) <= exportRunRowBytes {
			c.LeftBelowBound++
		}
		if above[int64(id)] {
			c.AboveLeft++
		}
	}
	c.LeftRows = len(left)
	for _, line := range fills {
		id, _ := line["audit_id"].(float64)
		if line["success"] == true && above[int64(id)] && !filled[int64(id)] {
			filled[int64(id)] = true
			c.AbovePerRow++
		}
	}
	for _, sql := range statements {
		q := sourceSQL(sql)
		switch {
		case strings.HasPrefix(q, "declare "+auditRunCursor+" "):
			c.RunDeclares++
		case strings.HasPrefix(q, "declare "+auditFillCursor+" "):
			c.PerRowDeclares++
		}
	}
	return c
}

// operations reports whether the counters agree with what the relays saw: batches and discovery
// reads were counted, every caller fill made a pure Window call, runs served rows, and the relays
// saw at least one DECLARE for each run and each per-row fill the batches counted, rounds that
// confirmed nothing adding theirs.
func (c exportDrainCounts) operations() bool {
	return c.Batches > 0 && c.Discovery > 0 && c.Windows >= c.Fills && c.Runs > 0 && c.RunRows > 0 &&
		c.RunDeclares >= c.Runs && c.PerRowDeclares >= c.PerRow
}

// paths reports whether ordinary rows went through runs and rows above the bound through the
// per-row fill: the confirmed batches' runs served at least ordinary rows, every row that left a
// run decodes above the run bound, and each of the above rows named left a run and took a
// successful per-row fill.
func (c exportDrainCounts) paths(ordinary, above int) bool {
	return c.RunRows >= ordinary && c.LeftBelowBound == 0 && c.AboveLeft == above && c.AbovePerRow == above
}

// exportBatchOperations records each confirmed batch's counters and judges drain-operations for
// the drain name: its counters against the relays' DECLAREs, and its paths. ordinary rows must
// come through runs; the rows above, above the run bound, must leave their runs for the per-row
// fill.
func exportBatchOperations(t *testing.T, x *exportRun, r *exportRig, name string, ordinary int, above ...int64) {
	t.Helper()
	var batches, runs, fills []map[string]any
	for slot, b := range r.brokers {
		if b == nil {
			continue
		}
		log := b.p.Log()
		for _, line := range recordsWith(log, "audit export batch confirmed", nil) {
			batches = append(batches, line)
			counters := map[string]any{"case": name, "broker": slot, "rows": line["rows"], "index": line["index"]}
			for _, field := range []string{"source_fills", "window_calls", "discovery_reads", "runs", "run_rows", "run_rows_left", "per_row_selections"} {
				counters[field] = line[field]
			}
			x.e.record("", "batch-operations", auditPass, "observed production counters per batch: discovery reads, caller fills and pure Windows, runs and the rows they served or that left them, and per-row fill selections", counters)
		}
		runs = append(runs, recordsWith(log, "audit projection run", nil)...)
		fills = append(fills, recordsWith(log, "audit projection fill", nil)...)
	}
	var statements []string
	for _, relay := range r.relays {
		for _, statement := range relay.Statements() {
			statements = append(statements, statement.SQL)
		}
	}
	bound := map[int64]bool{}
	for _, id := range above {
		bound[id] = true
	}
	c := exportDrainOperations(batches, runs, fills, statements, bound, func(generation string, id int64) int64 {
		n, err := exportDecodedRunBytes(r.ctx, r.db, generation, id)
		if err != nil {
			t.Fatal("measure the decoded source of a row that left a run: ", err)
		}
		return n
	})
	if c.Batches == 0 {
		x.unknown("drain-operations", name, "no batch was confirmed, so no batch counted its operations")
		return
	}
	if !c.Observed {
		x.unknown("drain-operations", name, "the tested binary did not expose its pure Window count and its run and per-row counters on every confirmed batch")
		return
	}
	x.judge("drain-operations", name, c.operations(), "discovery, caller fills, pure Windows, runs and per-row fills are counted apart, and the relays saw a DECLARE for each run and per-row fill counted", c)
	x.judge("drain-operations", name+"-paths", c.paths(ordinary, len(bound)), "ordinary rows go through runs; only rows above the run bound leave one, each for a per-row fill", map[string]any{"counts": c, "ordinary_rows": ordinary, "named_above_bound_rows": len(bound)})
}

// exportRunTiming records, for each broker of r, where a timed drain's source time went, from
// since on, as information outside any claim: its run transactions' count, durations and
// statements, and the time their FETCH FORWARD answers took on the server, which leaves the rest
// to the broker; the rows, rows left and end reasons of its run lines; its per-row fills; the
// grant-log page statements of the load beside it; and when its first run began after
// committed. It keeps durations and counts alone.
func exportRunTiming(x *exportRun, r *exportRig, name string, since, committed time.Time) {
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	quantiles := func(ds []time.Duration) map[string]float64 {
		if len(ds) == 0 {
			return nil
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		var sum time.Duration
		for _, d := range ds {
			sum += d
		}
		return map[string]float64{"p50_ms": ms(ds[len(ds)/2]), "p90_ms": ms(ds[len(ds)*9/10]), "max_ms": ms(ds[len(ds)-1]), "sum_ms": ms(sum)}
	}
	for slot, b := range r.brokers {
		if b == nil {
			continue
		}
		var runs, fills []time.Duration
		var fetch, pages time.Duration
		fetches, statements, pageStatements := 0, 0, 0
		first, lastEnd := time.Time{}, time.Time{}
		for _, tx := range r.relays[slot].Transactions() {
			if tx.Begin.Before(since) || tx.End.IsZero() {
				continue
			}
			switch sourceKindOf(tx) {
			case "run":
				runs = append(runs, tx.End.Sub(tx.Begin))
				if tx.End.After(lastEnd) {
					lastEnd = tx.End
				}
				statements += len(tx.Statements)
				if first.IsZero() || tx.Begin.Before(first) {
					first = tx.Begin
				}
				for _, s := range tx.Statements {
					if strings.HasPrefix(sourceSQL(s.SQL), "fetch forward ") && !s.End.IsZero() {
						fetches++
						fetch += s.End.Sub(s.Start)
					}
				}
			case "fill":
				fills = append(fills, tx.End.Sub(tx.Begin))
			}
		}
		for _, s := range r.relays[slot].Statements() {
			if !s.Start.Before(since) && resourceLogSQL(s.SQL) && !s.End.IsZero() {
				pageStatements++
				pages += s.End.Sub(s.Start)
			}
		}
		ended := map[string]int{}
		var rowsPerRun []int
		rows, left := 0, 0
		for _, line := range recordsWith(b.p.Log(), "audit projection run", nil) {
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(line["time"]))
			if at.Before(since) {
				continue
			}
			word, _ := line["ended"].(string)
			ended[word]++
			n, _ := line["rows"].(float64)
			l, _ := line["rows_left"].(float64)
			rowsPerRun = append(rowsPerRun, int(n))
			rows += int(n)
			left += int(l)
		}
		sort.Ints(rowsPerRun)
		perRun := map[string]int{}
		if len(rowsPerRun) > 0 {
			perRun = map[string]int{"min": rowsPerRun[0], "p50": rowsPerRun[len(rowsPerRun)/2], "max": rowsPerRun[len(rowsPerRun)-1]}
		}
		firstRun := -1.0
		if !first.IsZero() {
			firstRun = first.Sub(committed).Seconds()
		}
		// The broker's CPU while its runs drained (the first run's BEGIN to the last's end) and
		// over the whole case: how much of its 500m quota every goroutine of it spent, beside the
		// run times, so the share pages leave the exporter is read from a measurement.
		cpuDrain, cpuCase := cpuSpan{}, cpuSpan{}
		if !first.IsZero() {
			cpuDrain = r.cpu.span(slot, first, lastEnd)
		}
		cpuCase = r.cpu.span(slot, since, time.Now())
		x.e.record("", "run-timing", auditPass, "information: where the timed drain's source time went, outside any claim", map[string]any{
			"case": name, "broker": slot, "run_transactions": len(runs), "run_ms": quantiles(runs), "run_statements": statements,
			"fetch_forward": fetches, "fetch_forward_server_ms": ms(fetch), "run_lines": len(rowsPerRun), "run_rows": rows, "run_rows_left": left,
			"rows_per_run": perRun, "ended": ended, "per_row_fills": len(fills), "per_row_fill_ms": quantiles(fills),
			"page_statements": pageStatements, "page_server_ms": ms(pages), "first_run_after_commit_seconds": firstRun,
			"cpu_while_runs_drained": cpuDrain, "cpu_over_the_case": cpuCase, "cpu_sample_interval_seconds": cpuInterval.Seconds(),
		})
	}
}
