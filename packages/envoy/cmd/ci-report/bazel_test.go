package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

func TestBazelReporterMatchesCapturedRecords(t *testing.T) {
	t.Parallel()
	batches, err := readBazelResults("testdata/recorded-run/envoy-client", "envoy-client", "fec63b02f49734b0fcf9d820b8faf4bacf0c2cd3")
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]citarget.Record{}
	for _, batch := range batches {
		for _, record := range batch.Records {
			records[record.ID.Label] = record
		}
	}
	// The independent captured test-results.jsonl has these seven identities;
	// the runner XML headers hold 4,637/74 cases, with 87 skips in the former.
	if len(records) != 7 {
		t.Fatalf("captured invocation reported %d targets, want all seven", len(records))
	}
	for label, record := range records {
		if record.Status != "PASSED" || record.Execution != "executed" || record.ID.Run != 1 || record.ID.Shard != 1 || record.ID.Attempt != 1 {
			t.Fatalf("raw Bazel identity/outcome changed for %s: %+v", label, record)
		}
		external := label == "//packages/envoy-client:bun_test" || label == "//packages/envoy-client:bun_test_long"
		if slices.Contains(record.Tags, "external") != external {
			t.Fatalf("captured graph external tag disagrees for %s: %v", label, record.Tags)
		}
		wantCases := 0
		if label == "//packages/envoy-client:bun_test" {
			wantCases = 4637
		}
		if label == "//packages/envoy-client:bun_test_long" {
			wantCases = 74
		}
		if len(record.Cases) != wantCases {
			t.Fatalf("%s reports %d cases, captured runner XML declares %d", label, len(record.Cases), wantCases)
		}
	}
	skips := 0
	for _, test := range records["//packages/envoy-client:bun_test"].Cases {
		if test.Status == "skip" {
			skips++
		}
	}
	if skips != 87 {
		t.Fatalf("captured Bun skips=%d, want 87", skips)
	}
	if !slices.Contains(records["//packages/envoy-client:bun_test"].Cases, citarget.Case{Name: "test/relay-socket-stand-in.test.ts / a relay socket / the stand-in asks a test's own routes first, and the trade and 404 take what they leave", Status: "pass"}) {
		t.Fatal("the captured nested Bun identity was not preserved")
	}
}

func TestGoCasesKeepTheirOwnNestedTerminalEvents(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/capture-go/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := goCases(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []citarget.Case{{Name: "TestNested", Status: "fail"}, {Name: "TestNested/passes", Status: "pass"}, {Name: "TestNested/skips", Status: "skip"}, {Name: "TestNested/fails", Status: "fail"}, {Name: "TestAnother", Status: "pass"}} {
		if !slices.Contains(cases, want) {
			t.Fatalf("captured Go event missing: %+v, got %+v", want, cases)
		}
	}
	if _, err := goCases(append(slices.Clone(data), []byte(`{"Action":`)...)); err == nil {
		t.Fatal("partial Go event stream became successful empty data")
	}
}

func TestPlaywrightCasesKeepProjectsRetriesAndSkips(t *testing.T) {
	t.Parallel()
	path := filepath.Join("../../../..", "tools/bazelci/testdata/playwright-projects/report.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := playwrightCases(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("captured two-project report cases=%d, want six: %+v", len(cases), cases)
	}
	passes, skips := 0, 0
	for _, test := range cases {
		switch test.Status {
		case "pass":
			passes++
		case "skip":
			skips++
		}
	}
	if passes != 4 || skips != 2 {
		t.Fatalf("captured eventual outcomes: %d pass, %d skip; %+v", passes, skips, cases)
	}
}
