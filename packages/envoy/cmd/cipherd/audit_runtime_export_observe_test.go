//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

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

func exportBatchOperations(t *testing.T, x *exportRun, r *exportRig, name string) {
	t.Helper()
	var fills, windows, discovery int
	known := true
	batches := 0
	for slot, b := range r.brokers {
		if b == nil {
			continue
		}
		for _, line := range recordsWith(b.p.Log(), "audit export batch confirmed", nil) {
			batches++
			f, fok := line["source_fills"].(float64)
			d, dok := line["discovery_reads"].(float64)
			w, wok := line["window_calls"].(float64)
			observed, _ := line["window_calls_observed"].(bool)
			known = known && fok && dok && wok && observed
			fills += int(f)
			discovery += int(d)
			windows += int(w)
			x.e.record("", "batch-operations", auditPass, "observed production counters, discovery and fills separate", map[string]any{"case": name, "broker": slot, "source_fills": int(f), "window_calls": int(w), "window_calls_observed": observed, "discovery_reads": int(d), "rows": line["rows"], "index": line["index"]})
		}
	}
	selects := 0
	for _, relay := range r.relays {
		for _, statement := range relay.Statements() {
			if strings.HasPrefix(exportSQLSpace(statement.SQL), "declare audit_projection_v1 ") {
				selects++
			}
		}
	}
	if !known {
		x.unknown("drain-operations", name, "the tested binary did not expose an observed pure Window count")
		return
	}
	x.judge("drain-operations", name, batches > 0 && discovery > 0 && windows >= fills && selects >= fills, "caller fills, pure Windows and actual indexed selections are counted; discovery is separate", map[string]any{"batches": batches, "fills": fills, "windows": windows, "discovery_reads": discovery, "projection_selections": selects})
}
