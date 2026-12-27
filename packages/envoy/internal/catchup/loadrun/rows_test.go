//go:build catchupload

package loadrun

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func writeRow[T any](rows Rows[T], row T) {
	rows.file.put(rows.file.reserve(), row)
}

func diskRows[T any](t *testing.T, rows ...T) Rows[T] {
	t.Helper()
	disk := Rows[T]{file: must(createRowFile(t.TempDir(), "rows", true))}
	t.Cleanup(func() { _ = disk.file.close() })
	for _, row := range rows {
		writeRow(disk, row)
	}
	if err := disk.file.flush(); err != nil {
		t.Fatal(err)
	}
	return disk
}

func accountedReport(requests Rows[Request], count, unavailable uint64) Report {
	measured := Measure{Count: count, Unavailable: unavailable}
	return Report{
		Parameters: Run{Name: "accounted", Duration: time.Second},
		Seconds:    []Second{{Index: 0}},
		Requests:   requests,
		Latency:    measured,
		Receipts:   measured,
	}
}

func TestAccountingReadsEveryRecordedRequest(t *testing.T) {
	admitted := Request{ID: "admitted", Outcome: "admitted"}
	held := Request{ID: "held", Outcome: "unavailable"}
	lost := Request{ID: "lost", Outcome: "error", Error: "timeout"}
	for _, row := range []struct {
		name     string
		requests []Request
		accepted bool
	}{
		{"complete", []Request{admitted, held, admitted}, true},
		{"last-request-failed", []Request{admitted, held, lost}, false},
		{"request-missing", []Request{admitted, held}, false},
		{"request-outside-the-population", []Request{admitted, held, admitted, admitted}, false},
		{"held-answer-missing", []Request{admitted, admitted, admitted}, false},
		{"held-answer-uncounted", []Request{admitted, held, held}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := accountedReport(diskRows(t, row.requests...), 3, 1)
			if err := report.CheckAccounting(); (err == nil) != row.accepted {
				t.Fatalf("accounting of recorded requests returned %v, want accepted %t", err, row.accepted)
			}
		})
	}
}

func TestPageChecksReadEveryRecordedPage(t *testing.T) {
	page := func(stream string, passes ...PagePass) Page {
		return Page{Stream: stream, Filter: "subject", StartSequence: 1, Passes: passes}
	}
	one, two, short, three := PagePass{Number: 1}, PagePass{Number: 2}, PagePass{Number: 2, Short: true}, PagePass{Number: 3}
	complete := page("ENVOY_NOTIFICATIONS", one, two)
	for _, row := range []struct {
		name     string
		single   bool
		pages    []Page
		accepted bool
	}{
		{"double-read", false, []Page{complete, page("ENVOY_MAILBOXES", one), page("ENVOY_NOTIFICATIONS", one, short, three)}, true},
		{"single-read", true, []Page{page("ENVOY_NOTIFICATIONS", one)}, true},
		{"no-page", false, nil, false},
		{"last-page-read-once", false, []Page{complete, page("ENVOY_NOTIFICATIONS", one)}, false},
		{"third-pass-without-a-short-second", false, []Page{complete, page("ENVOY_NOTIFICATIONS", one, two, three)}, false},
		{"passes-out-of-order", false, []Page{complete, page("ENVOY_NOTIFICATIONS", two, one)}, false},
		{"mailbox-read-twice", false, []Page{complete, page("ENVOY_MAILBOXES", one, two)}, false},
		{"second-pass-when-single", true, []Page{complete}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := Report{SinglePageRead: row.single, Pages: diskRows(t, row.pages...)}
			if err := report.CheckPages(); (err == nil) != row.accepted {
				t.Fatalf("the check of recorded pages returned %v, want accepted %t", err, row.accepted)
			}
		})
	}
}

func TestRowsThatCannotBeWrittenOrReadBackFailTheChecksAndTheReport(t *testing.T) {
	admitted := Request{ID: "admitted", Outcome: "admitted"}
	for _, row := range []struct {
		name   string
		damage func(t *testing.T, rows Rows[Request])
	}{
		{"write-refused", func(t *testing.T, rows Rows[Request]) {
			if err := rows.file.data.Close(); err != nil {
				t.Fatal(err)
			}
			writeRow(rows, admitted)
			if err := rows.file.flush(); err == nil {
				t.Error("a refused write was not reported when the rows were sealed")
			}
		}},
		{"row-cut-short", func(t *testing.T, rows Rows[Request]) {
			if err := os.Truncate(rows.file.data.Name(), rows.file.size-2); err != nil {
				t.Fatal(err)
			}
		}},
		{"place-lost", func(t *testing.T, rows Rows[Request]) {
			if err := os.Truncate(rows.file.places.Name(), rowPlaceBytes); err != nil {
				t.Fatal(err)
			}
		}},
		{"row-never-completed", func(_ *testing.T, rows Rows[Request]) {
			rows.reserve()
			writeRow(rows, admitted)
			_ = rows.file.flush()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows := diskRows(t, admitted, admitted)
			row.damage(t, rows)
			report := accountedReport(rows, uint64(rows.Len()), 0)
			if err := report.CheckAccounting(); err == nil {
				t.Error("accounting accepted rows that cannot be read back")
			}
			if err := (&Load{Report: report}).Artifact(t.TempDir()); err == nil {
				t.Error("a report was written without a row that cannot be read back")
			}
		})
	}
}

func TestSequentialRowsCutShortFailTheChecksAndTheReport(t *testing.T) {
	rows := Rows[Request]{file: must(createRowFile(t.TempDir(), "rows", false))}
	t.Cleanup(func() { _ = rows.file.close() })
	first := Request{ID: "first", Outcome: "admitted"}
	writeRow(rows, first)
	firstEnds := rows.file.size
	writeRow(rows, Request{ID: "second", Outcome: "admitted"})
	if err := rows.file.flush(); err != nil {
		t.Fatal(err)
	}
	report := accountedReport(rows, 2, 0)
	if err := report.CheckAccounting(); err != nil {
		t.Fatalf("complete sequential rows were refused: %v", err)
	}
	for _, size := range []int64{rows.file.size - 2, firstEnds} {
		if err := os.Truncate(rows.file.data.Name(), size); err != nil {
			t.Fatal(err)
		}
		if err := report.CheckAccounting(); err == nil {
			t.Errorf("accounting accepted rows cut to %d bytes", size)
		}
		if err := (&Load{Report: report}).Artifact(t.TempDir()); err == nil {
			t.Errorf("a report was written from rows cut to %d bytes", size)
		}
	}
}

func TestAReportWithoutProcessObservationsStillReads(t *testing.T) {
	const text = `{
  "parameters": {"Name": "TestCatchupLoadRollout", "Replicas": 12, "Offers": [{"Kind": "session", "PerSecond": 1183.5, "Contexts": 21450}], "Rollout": false, "RolloutSteps": 0, "Producers": 0, "Duration": 1000000000, "WarmUp": 5000000000},
  "seconds": [{"second": 0, "kinds": {"session": {"offered": 2, "admitted": 1, "refused": 1, "unavailable": 1, "reasons": {"unavailable": 1}}}, "latency": {"count": 2, "unavailable": 1}, "receipts": {"count": 2, "unavailable": 1}}],
  "requests": [
    {"id": "48ecfd3a7b71b4be0f39e5744223fffd", "kind": "session", "context": "sid.cid", "second": 0, "offered_at": "2026-12-27T09:33:54.8Z", "sent_at": "2026-12-27T09:33:54.9Z", "answered_at": "2026-12-27T09:33:55Z", "latency_seconds": 0.2, "outcome": "admitted"},
    {"id": "1ee00730", "kind": "session", "context": "sid.cid", "second": 0, "offered_at": "2026-12-27T09:33:54Z", "sent_at": "2026-12-27T09:33:54Z", "answered_at": "2026-12-27T09:33:54.1Z", "latency_seconds": 0.1, "outcome": "unavailable", "refusal": "unavailable", "retry_after_ms": 1000}
  ],
  "pages": [{"replica": 3, "stream": "ENVOY_NOTIFICATIONS", "filter": "notifications.team.load.000001", "start_sequence": 1, "at": "2026-12-27T09:33:54.95Z", "passes": [{"number": 1, "short": false}, {"number": 2, "short": false}]}],
  "third_pass_pages": null,
  "stream_calls": [{"at": "2026-12-27T09:33:54Z", "operation": "STREAM.INFO", "stream": "KV_records", "filter": "head", "reply": "", "listed": false, "response_at": "2026-12-27T09:33:54Z", "guard": 1}],
  "guards": [{"replica": 3, "kind": "creation", "subject": "head", "at": "2026-12-27T09:33:54Z", "calls": null}],
  "latency": {"count": 2, "unavailable": 1, "p95_seconds": 0.2, "p99_seconds": 0.2},
  "receipts": {"count": 2, "unavailable": 1, "p95_seconds": 0.2, "p99_seconds": 0.2}
}`
	var report Report
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	if err := report.CheckAccounting(); err != nil {
		t.Error(err)
	}
	if err := report.CheckPages(); err != nil {
		t.Error(err)
	}
	requests := readRows(t, report.Requests)
	if len(requests) != 2 || requests[1].ID != "1ee00730" || requests[1].RetryAfterMs != 1000 || requests[0].LatencySeconds != .2 {
		t.Errorf("read requests %+v", requests)
	}
	if report.ThirdPassPages.Len() != 0 || report.StreamCalls.Len() != 1 || report.Guards.Len() != 1 {
		t.Errorf("read %d third-pass pages, %d leader reads and %d guards, want 0, 1 and 1", report.ThirdPassPages.Len(), report.StreamCalls.Len(), report.Guards.Len())
	}
}
