package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

func TestRanReportReaderKeepsRetriedRows(t *testing.T) {
	report, err := os.ReadFile(testdata("playwright", "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := retriedRows(report)
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0], "passes once its marker exists (failed on try 1)") {
		t.Errorf("the retried report names %q (%v), want its one row, failed on try 1", rows, err)
	}
	passed, err := os.ReadFile(testdata("artifacts", "executed", "results", "testlogs", "d000003", "test.outputs", "playwright-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := retriedRows(passed); err != nil || len(rows) != 0 {
		t.Errorf("a report whose rows passed names %q (%v)", rows, err)
	}
	if _, err := retriedRows([]byte(`{"config": {}}`)); err == nil {
		t.Errorf("a report with no suites reads as one with no failed row")
	}
}

func TestRanTakesARetriedDispatchBrowserRowAsAFailure(t *testing.T) {
	report, err := os.ReadFile(testdata("playwright-projects", "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	const row = "projects.e2e.ts > the describe suite > passes on its retry in chromium (failed on try 1)"
	if rows, err := retriedRows(report); err != nil || !slices.Equal(rows, []string{row}) {
		t.Fatalf("the report names %q (%v), want its one flaky row", rows, err)
	}
	run := func(report []byte) result {
		t.Helper()
		j := newJob(t, "browser", 1)
		s := j.add(t, uploads, "browser-retry", 1)
		withReport(t, s.results, report)
		return runRan(t, s.results)
	}
	run(report).require(t, 0, "//:browser_retry_test failed")

	var r map[string]any
	if err := json.Unmarshal(report, &r); err != nil {
		t.Fatal(err)
	}
	spec := r["suites"].([]any)[0].(map[string]any)["suites"].([]any)[0].(map[string]any)["specs"].([]any)[0].(map[string]any)
	flaky := spec["tests"].([]any)[0].(map[string]any)
	if flaky["projectName"] != "chromium" || flaky["status"] != "flaky" {
		t.Fatalf("the report's first test is %v of %v, want the flaky chromium one", flaky["status"], flaky["projectName"])
	}
	flaky["status"] = "expected"
	flaky["results"] = flaky["results"].([]any)[1:]
	flaky["results"].([]any)[0].(map[string]any)["retry"] = float64(0)
	passed, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := retriedRows(passed); err != nil || len(rows) != 0 {
		t.Fatalf("the control report names %q (%v), want no row", rows, err)
	}
	run(passed).require(t, 0, "//:browser_retry_test ran")
}

func withReport(t *testing.T, results string, report []byte) {
	t.Helper()
	const rel = "testlogs/d000001/test.outputs/playwright-report.json"
	path := filepath.Join(results, filepath.FromSlash(rel))
	if err := os.WriteFile(path, report, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, size, err := bep.FileDigest(path)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(results, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m bep.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for i := range m.Directories {
		for j := range m.Directories[i].Members {
			if mem := &m.Directories[i].Members[j]; mem.Path == rel {
				mem.SHA256, mem.Bytes = sum, size
			}
		}
	}
	for i := range m.Results {
		for j := range m.Results[i].Reports {
			if rep := &m.Results[i].Reports[j]; rep.Path == rel {
				rep.SHA256, rep.Bytes = sum, size
			}
		}
	}
	data, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
