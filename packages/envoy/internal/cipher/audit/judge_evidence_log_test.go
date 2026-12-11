package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// capturedEntries is testdata/calls.json's entries, each as gcloud wrote it.
func capturedEntries() ([]json.RawMessage, error) {
	raw, err := os.ReadFile("testdata/calls.json")
	if err != nil {
		return nil, err
	}
	var entries []json.RawMessage
	return entries, json.Unmarshal(raw, &entries)
}

// TestTheCapturedLogEntriesHaveTheirShape reads testdata/calls.json, three entries of the broker's
// container as `gcloud logging read --format=json` wrote them (testdata/README.md): the airlock's
// call line, of a grant no judge decided, reads as a call line of its grant with no member, at the
// entry's timestamp, which is outside the payload and not the payload's own time; the two edge
// request lines are no evidence line. Then the same entries with a call record, a start line and a
// horizon line in the captured envelope read each record back, and an envelope that holds two
// timestamps, or no jsonPayload message where the line needs one, is read as gcloud would never
// write it.
func TestTheCapturedLogEntriesHaveTheirShape(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/calls.json")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := readEntries(raw)
	if err != nil || len(entries) != 3 {
		t.Fatalf("read %d entries: %v", len(entries), err)
	}
	call := entries[0]
	at := time.Date(2026, 12, 7, 18, 8, 40, 895651096, time.UTC)
	if call.Line != LineCall || call.Grant != "00000000-0000-4000-8000-000000000002" || call.Call != nil || !call.Time.Equal(at) {
		t.Errorf("the captured call line reads as %s", mustJSON(call))
	}
	for _, edge := range entries[1:] {
		if edge.Line != LineOther || edge.Grant != "" || edge.Call != nil || edge.Time.IsZero() {
			t.Errorf("an edge request line reads as %s", mustJSON(edge))
		}
	}

	horizon := HorizonLine{CreatedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC), Sealed: true,
		CompleteThrough: time.Date(2026, 12, 7, 10, 5, 0, 500000000, time.UTC)}
	horizon.Generation, _ = ParseSourceGeneration(fixtureIncarnation)
	horizon.Cursor, _ = ParseCursor(horizon.Generation, "x-00000000000000000042-0000000000000000007")
	lines, err := readEntries(entriesOf(t,
		map[string]any{"message": AirlockCallMessage, "grant": fixtureGrant, "time": "2026-12-07T18:00:00.1Z", "judge_evidence": fixtureCallEvidence()},
		map[string]any{"message": EvidenceStopMessage, "time": "2026-12-07T18:00:01Z", "judge_evidence": map[string]any{"version": 1, "incarnation": fixtureIncarnation, "seq": 9}},
		map[string]any{"message": HorizonMessage, "time": "2026-12-07T18:00:02Z", "generation": fixtureIncarnation, "created_at": "2026-12-07T10:00:00Z",
			"cursor": horizon.Cursor.Position(), "sealed": true, "complete_through": "2026-12-07T10:05:00.5Z"},
	))
	if err != nil || len(lines) != 3 || lines[0].Call == nil || lines[0].Call.Seq != 7 || lines[1].Line != LineStop || lines[1].Process.Seq != 9 ||
		lines[2].Line != LineHorizon || lines[2].Horizon.Generation != horizon.Generation || lines[2].Horizon.Cursor != horizon.Cursor ||
		!lines[2].Horizon.CreatedAt.Equal(horizon.CreatedAt) || !lines[2].Horizon.CompleteThrough.Equal(horizon.CompleteThrough) || !lines[2].Horizon.Sealed {
		t.Fatalf("the evidence lines read as %s, %v", mustJSON(lines), err)
	}
	_, err = readEntries(entriesOf(t, map[string]any{"message": EvidenceStartMessage, "judge_evidence": map[string]any{"version": 1, "incarnation": fixtureIncarnation, "seq": 3}}))
	if err == nil || !strings.Contains(err.Error(), "jsonPayload.judge_evidence.seq") {
		t.Errorf("a start line of seq 3 read as %v", err)
	}
	_, err = readEntries(entriesOf(t, map[string]any{"message": EvidenceMarkMessage}))
	if err == nil || !strings.Contains(err.Error(), "jsonPayload.judge_evidence: missing member") {
		t.Errorf("a mark line with no member read as %v", err)
	}

	captured, err := capturedEntries()
	if err != nil {
		t.Fatal(err)
	}
	for name, changed := range map[string]string{
		"a timestamp named twice":   strings.Replace(string(captured[0]), `"timestamp":`, `"timestamp": "2026-12-07T18:08:40Z", "timestamp":`, 1),
		"no timestamp":              strings.Replace(string(captured[0]), `"timestamp":`, `"when":`, 1),
		"a timestamp in a zone":     strings.Replace(string(captured[0]), `"2026-12-07T18:08:40.895651096Z"`, `"2026-12-07T19:08:40.895651096+01:00"`, 1),
		"a payload in another case": strings.Replace(string(captured[0]), `"jsonPayload":`, `"jsonpayload":`, 1),
	} {
		if changed == string(captured[0]) {
			t.Fatalf("%s: the change changed nothing", name)
		}
		_, err := readEntries([]byte("[" + changed + "]"))
		var form *EvidenceFormError
		if !errors.As(err, &form) || form.Record != "log entry 0" {
			t.Errorf("%s: read as %v", name, err)
		}
	}
	for name, file := range map[string]string{
		"an object, not an array":    `{"entries":[]}`,
		"a cut array":                string(raw[:len(raw)/2]),
		"data after the array":       string(raw) + "[]",
		"an entry that is no object": `[1]`,
	} {
		var form *EvidenceFormError
		if _, err := readEntries([]byte(file)); !errors.As(err, &form) {
			t.Errorf("%s: read as %v", name, err)
		}
	}
	if entries, err := readEntries([]byte("[]\n")); err != nil || len(entries) != 0 {
		t.Errorf("an empty listing of entries: %d, %v", len(entries), err)
	}
	failing := &failedJSONReader{data: raw[:100]}
	var form *EvidenceFormError
	if _, err := readEntries(nil); !errors.As(err, &form) {
		t.Errorf("an empty file: %v", err)
	}
	if err := ReadEvidenceEntries(failing, func(EvidenceEntry) error { return nil }); err == nil || errors.As(err, &form) {
		t.Errorf("a failed read is a form failure: %v", err)
	}
}

// TestTheCapturedFlatListingParsesToItsObjects reads testdata/listing-captured.txt, a flat
// `gcloud storage ls` listing of three objects (testdata/README.md): each line is one gs:// object
// URL of one bucket, and it parses to that bucket and the object's name. The captured objects are
// no audit objects, so this holds the line's syntax alone; which keys of an archive a name is, the
// archive's reader decides. The lines a listing that is not flat writes are refused, each an
// *EvidenceFormError: a --recursive header, its blank line, a prefix, the bucket alone, and a line
// with any other text.
func TestTheCapturedFlatListingParsesToItsObjects(t *testing.T) {
	t.Parallel()
	file, err := os.Open("testdata/listing-captured.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var names []string
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		object, err := ParseListingLine(lines.Text())
		if err != nil || object.Bucket != "example-bucket" {
			t.Fatalf("the captured line %q parses to %+v, %v", lines.Text(), object, err)
		}
		names = append(names, object.Name)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, " ") != "in/ACME-1/run-1/notes-a.md in/ACME-1/run-1/notes-b.md in/ACME-1/run-1/notes-c.md" {
		t.Fatalf("the captured listing names %q", names)
	}
	for _, line := range []string{
		"gs://example-bucket/audit/v1/:", "gs://example-bucket/:", "", "gs://example-bucket", "gs://example-bucket/",
		"gs://example-bucket/audit/v1/", "https://storage.googleapis.com/example-bucket/audit/v1/x", "gs://Example-Bucket/x",
		"gs://ex/x", "gs://-bucket/x", " gs://example-bucket/x", "gs://example-bucket/x\r", "gs://example-bucket/a\tb",
		"gs://example-bucket/" + strings.Repeat("x", 1025), "gs://example-bucket/\xff", "gs://example-bucket/..",
		"   2026-12-07T10:00:00Z  gs://example-bucket/x",
	} {
		object, err := ParseListingLine(line)
		var form *EvidenceFormError
		if !errors.As(err, &form) || form.Record != "listing.txt" || object != (ListedObject{}) {
			t.Errorf("the line %q parses to %+v, %v", line, object, err)
		}
		if err != nil && line != "" && strings.Contains(err.Error(), strings.TrimSpace(line)) {
			t.Errorf("the refusal of %q names the line", line)
		}
	}
	for _, line := range []string{"gs://example-bucket/audit/v1/g/x.ndjson", "gs://a.b.example-bucket_1/x y", "gs://abc/" + strings.Repeat("x", 1024)} {
		if _, err := ParseListingLine(line); err != nil {
			t.Errorf("the object URL %q is refused: %v", line, err)
		}
	}
	if _, err := ParseListingLine("gs://example-bucket/x\nsecond"); err == nil || bytes.Contains([]byte(err.Error()), []byte("second")) {
		t.Errorf("a line holding a line break: %v", err)
	}
}
