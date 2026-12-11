package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestBazelReporterMatchesCapturedRecords(t *testing.T) {
	t.Parallel()
	configurationData, err := os.ReadFile("testdata/recorded-run/envoy-client/configs.json")
	if err != nil {
		t.Fatal(err)
	}
	var configurations []string
	if err := json.Unmarshal(configurationData, &configurations); err != nil || configurations == nil {
		t.Fatalf("captured declared flags are not a complete array: %q, %v", configurationData, err)
	}
	bep, err := os.ReadFile("testdata/recorded-run/envoy-client/bep.json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(bep))
	started, declared := 0, []string{}
	for {
		var event struct {
			Started *struct{ OptionsDescription string } `json:"started"`
		}
		err := decoder.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if event.Started == nil {
			continue
		}
		started++
		for _, option := range strings.Fields(event.Started.OptionsDescription) {
			if configuration, found := strings.CutPrefix(option, "--config="); found && configuration != "ci" {
				declared = append(declared, configuration)
			}
		}
	}
	slices.Sort(declared)
	declared = slices.Compact(declared)
	if started != 1 || !slices.Equal(configurations, declared) {
		t.Fatalf("configs.json=%v disagrees with %d captured starts' --config flags minus ci: %v", configurations, started, declared)
	}
	batches, err := readBazelResults("testdata/recorded-run/envoy-client", "envoy-client", "fec63b02f49734b0fcf9d820b8faf4bacf0c2cd3")
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]citarget.Record{}
	for _, batch := range batches {
		if batch.Configuration != "" {
			t.Fatalf("plain invocation configuration=%q, want empty", batch.Configuration)
		}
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

// The execution kind of each reported result is BEP's alone. The shared capture copies a kind
// into test-results.jsonl, and the reporter never reads that copy: a copy that says a reused
// result executed, or the reverse, or says nothing, changes no reported kind, while a status that
// disagrees with BEP still refuses the capture. The genuine captured invocation keeps its BEP
// kind when a scratch copy of its records says otherwise.
func TestBazelExecutionKindComesFromBuildEventsAlone(t *testing.T) {
	t.Parallel()
	rows := []struct {
		label, copied, want string
		local, remote       bool
	}{
		{label: "//example:executed_test", copied: "reused-local", want: "executed"},
		{label: "//example:local_test", copied: "executed", want: "reused-local", local: true},
		{label: "//example:remote_test", want: "reused-remote", remote: true},
	}
	capture := func(t *testing.T, failed string) string {
		t.Helper()
		directory := t.TempDir()
		writeFile(t, filepath.Join(directory, "configs.json"), "[]")
		var bep, records bytes.Buffer
		for _, row := range rows {
			fmt.Fprintf(&bep, `{"id":{"targetConfigured":{"label":%q}},"configured":{"targetKind":"sh_test rule"}}`+"\n", row.label)
			id := citarget.ResultID{Label: row.label, Configuration: citarget.ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1}
			var event bazelEvent
			event.ID.Result, event.Result.Status = &id, "PASSED"
			event.Result.Local, event.Result.Execution.Remote = row.local, row.remote
			copied := map[string]any{"id": id, "status": "PASSED"}
			if row.label == failed {
				copied["status"] = "FAILED"
			}
			if row.copied != "" {
				copied["execution"] = row.copied
			}
			if err := json.NewEncoder(&bep).Encode(event); err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(&records).Encode(copied); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(directory, "bep.json"), bep.String())
		writeFile(t, filepath.Join(directory, "test-results.jsonl"), records.String())
		return directory
	}
	t.Run("each kind is its build event's, whatever the copy says", func(t *testing.T) {
		batches, err := readBazelResults(capture(t, ""), "checks", otherSHA)
		if err != nil || len(batches) != 1 || len(batches[0].Records) != len(rows) {
			t.Fatalf("the capture gave %+v, %v", batches, err)
		}
		for _, row := range rows {
			index := slices.IndexFunc(batches[0].Records, func(record citarget.Record) bool { return record.ID.Label == row.label })
			if index < 0 || batches[0].Records[index].Execution != row.want {
				t.Errorf("%s (copied kind %q) reports %+v, want BEP's kind %q", row.label, row.copied, batches[0].Records, row.want)
			}
		}
	})
	t.Run("a status that disagrees with its build event still refuses the capture", func(t *testing.T) {
		if batches, err := readBazelResults(capture(t, rows[1].label), "checks", otherSHA); err == nil || !strings.Contains(err.Error(), "disagrees with Bazel for "+rows[1].label) || batches != nil {
			t.Fatalf("a copied status unlike BEP's gave %+v, %v", batches, err)
		}
	})
	t.Run("the captured invocation keeps its build events' kind", func(t *testing.T) {
		fixture, err := filepath.Abs("testdata/recorded-run/envoy-client")
		if err != nil {
			t.Fatal(err)
		}
		directory := t.TempDir()
		for _, name := range []string{"bep.json", "configs.json", "testlogs"} {
			if err := os.Symlink(filepath.Join(fixture, name), filepath.Join(directory, name)); err != nil {
				t.Fatal(err)
			}
		}
		captured, err := os.ReadFile(filepath.Join(fixture, "test-results.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var rewritten bytes.Buffer
		for line := range strings.Lines(string(captured)) {
			var record map[string]json.RawMessage
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatal(err)
			}
			if string(record["execution"]) != `"executed"` {
				t.Fatalf("the captured record holds no copied executed kind: %s", line)
			}
			record["execution"] = json.RawMessage(`"reused-remote"`)
			if err := json.NewEncoder(&rewritten).Encode(record); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(directory, "test-results.jsonl"), rewritten.String())
		batches, err := readBazelResults(directory, "envoy-client", otherSHA)
		if err != nil {
			t.Fatal(err)
		}
		reported := 0
		for _, batch := range batches {
			for _, record := range batch.Records {
				reported++
				if record.Execution != "executed" {
					t.Errorf("%s reports %q from a rewritten copy, want BEP's executed", record.ID.Label, record.Execution)
				}
			}
		}
		if reported != 7 {
			t.Fatalf("the captured invocation reported %d results, want all seven", reported)
		}
	})
}

// The reporter's total deadline (--deadline), which the action sets below the whole report
// step's timeout-minutes, ends a Bazel report run with the reporter's own lines rather than the
// runner's cut. The built reporter sends the three snapshots of the configured selection to the
// stub: a deadline already passed sends none, and each line names the deadline and that nothing
// of it was written; a call still out at the deadline (the stub's hang) is ended then, well
// before callBound, its line naming the deadline and an unknown outcome and never a stored
// report, and the two later snapshots are not sent; a deadline that does not come changes
// nothing; and a deadline that is no RFC 3339 time makes no call. Each unfinished report exits 1.
func TestTheReportersTotalDeadlineNamesEachReportItDidNotFinish(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	selection, err := filepath.Abs("testdata/configured-selection.json")
	if err != nil {
		t.Fatal(err)
	}
	checks := []string{`Bazel selection configuration ""`, `Bazel selection configuration "race"`, `Bazel selection configuration "natslive race"`}
	run := func(t *testing.T, mode, deadline string) (result, stub, time.Duration) {
		t.Helper()
		s := newStub(t)
		started := time.Now()
		got := runReporter(t, binary, t.TempDir(), s.env(mode), "--bazel-selection", selection, "--commit", otherSHA, "--project", "ACME", "--dispatch-cli", s.path, "--deadline", deadline)
		return got, s, time.Since(started)
	}
	notSent := func(deadline string) string {
		return "not sent: the reporter's total deadline, " + deadline + " (--deadline), passed before this report's call, so nothing of it was written"
	}
	t.Run("a deadline already passed sends nothing and names each report", func(t *testing.T) {
		t.Parallel()
		deadline := time.Now().Add(-time.Second).UTC().Format(time.RFC3339)
		got, s, _ := run(t, "store", deadline)
		var want []line
		for _, check := range checks {
			want = append(want, line{Check: check, Outcome: "failed", Why: notSent(deadline)})
		}
		expectLines(t, got.stdout, want)
		if calls := s.calls(t); got.code != 1 || len(calls) != 0 || !strings.Contains(got.stderr, "passed: 3 of 3 Bazel reports were not sent") {
			t.Errorf("exit %d after %d calls, stderr %q; want exit 1, no call and the deadline named", got.code, len(calls), got.stderr)
		}
	})
	t.Run("a call still out at the deadline is ended, and the later reports are not sent", func(t *testing.T) {
		t.Parallel()
		// Whole seconds, as RFC 3339 writes them; 6 s is many times what the stub takes to start.
		deadline := time.Now().Add(6 * time.Second).Truncate(time.Second).UTC().Format(time.RFC3339)
		got, s, took := run(t, "hang", deadline)
		ended := "the reporter's total deadline, " + deadline + " (--deadline), passed while the dispatch command ran, so the reporter ended it: the write may have gone out, and no answer said whether Dispatch stored it; a second run of the step is safe, since Dispatch keeps each result. The dispatch command printed: the write went out"
		expectLines(t, got.stdout, []line{
			{Check: checks[0], Outcome: "failed", Exit: new(-1), Why: ended},
			{Check: checks[1], Outcome: "failed", Why: notSent(deadline)},
			{Check: checks[2], Outcome: "failed", Why: notSent(deadline)},
		})
		if calls := s.calls(t); got.code != 1 || len(calls) != 1 || took >= callBound/2 {
			t.Errorf("exit %d after %d calls in %s; want exit 1 after one call, ended by the deadline and not by callBound (%s)", got.code, len(calls), took, callBound)
		}
	})
	t.Run("a deadline that does not come keeps every call", func(t *testing.T) {
		t.Parallel()
		got, s, _ := run(t, "store", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		lines := parseLines(t, got.stdout)
		if calls := s.calls(t); got.code != 0 || len(calls) != 3 || len(lines) != 3 {
			t.Fatalf("exit %d after %d calls, %d lines: %s", got.code, len(calls), len(lines), got.stderr)
		}
		for index, l := range lines {
			if l.Check != checks[index] || l.Outcome != "reported" || l.ResultID == "" {
				t.Errorf("snapshot %d was not stored as before: %+v", index, l)
			}
		}
	})
	t.Run("a deadline that is no RFC 3339 time makes no call", func(t *testing.T) {
		t.Parallel()
		got, s, _ := run(t, "store", "tomorrow")
		if calls := s.calls(t); got.code != 2 || got.stdout != "" || len(calls) != 0 || !strings.Contains(got.stderr, `--deadline is an RFC 3339 time, such as 2026-12-10T15:04:05Z, not "tomorrow"`) {
			t.Errorf("exit %d after %d calls, stdout %q, stderr %q; want exit 2 with no call", got.code, len(calls), got.stdout, got.stderr)
		}
	})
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
	t.Run("Go metadata does not discard terminal cases", func(t *testing.T) {
		cases, err := goCases([]byte("{\"Action\":\"attr\",\"Test\":\"TestA\",\"Key\":\"owner\",\"Value\":\"checks\"}\n{\"Action\":\"artifacts\",\"Test\":\"TestA\"}\n{\"Action\":\"pass\",\"Test\":\"TestA\"}\n"))
		if err != nil || !slices.Equal(cases, []citarget.Case{{Name: "TestA", Status: "pass"}}) {
			t.Fatalf("metadata-bearing test2json stream gave %+v, %v", cases, err)
		}
	})
}

func TestCaseBearingLogsNeedStructuredReports(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "testlogs", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(directory, "testlogs", "checks", "test.log"), "Running 12 tests using 4 workers\n")
	var event bazelEvent
	event.Result.Outputs = append(event.Result.Outputs, struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}{Name: "test.log", URI: "file:///captured/testlogs/checks/test.log"})
	reader := bazelCases{directory: directory}
	defer reader.close()
	if cases, err := reader.read("sh_test rule", event); err == nil || !strings.Contains(err.Error(), "case-bearing runner") {
		t.Fatalf("Playwright log without its report gave %+v, %v", cases, err)
	}
}

func TestGoResultAssociationsKeepIdentityAndErrors(t *testing.T) {
	t.Parallel()
	t.Run("captured runner through the shared converter", func(t *testing.T) {
		const fixture = "testdata/capture-go-pipeline"
		batches, err := readBazelResults(fixture, "capture-go", otherSHA)
		if err != nil || len(batches) != 1 || len(batches[0].Records) != 1 {
			t.Fatalf("captured conversion pipeline gave %+v, %v", batches, err)
		}
		record := batches[0].Records[0]
		if record.Status != "FAILED" || record.Execution != "executed" || record.ID.Label != "//packages/envoy/cmd/ci-report/testdata/capture-go:capture_go_test" {
			t.Fatalf("captured result identity changed: %+v", record)
		}
		for _, want := range []citarget.Case{{Name: "TestNested", Status: "fail"}, {Name: "TestNested/passes", Status: "pass"}, {Name: "TestNested/skips", Status: "skip"}, {Name: "TestNested/fails", Status: "fail"}, {Name: "TestAnother", Status: "pass"}} {
			if !slices.Contains(record.Cases, want) {
				t.Errorf("captured converter result omits %+v: %+v", want, record.Cases)
			}
		}
		directory := t.TempDir()
		if err := os.CopyFS(directory, os.DirFS(fixture)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(directory, "go-cases.jsonl")); err != nil {
			t.Fatal(err)
		}
		if batches, err := readBazelResults(directory, "capture-go", otherSHA); err == nil || batches != nil {
			t.Fatalf("missing captured association became a report: %+v, %v", batches, err)
		}
	})
	captured, err := os.ReadFile("testdata/capture-go/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	first := citarget.ResultID{Label: "//example:go_test", Configuration: citarget.ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1}
	second := first
	second.Run = 2
	association := func(id citarget.ResultID, events string) string {
		encoded, err := json.Marshal(map[string]any{"id": id, "events": events})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded) + "\n"
	}
	for _, row := range []struct {
		name, associations, want string
	}{
		{"out of order and first duplicate wins", association(second, "two.jsonl") + association(first, "one.jsonl") + association(first, "../wrong.jsonl"), ""},
		{"missing identity", association(second, "two.jsonl"), "no case stream"},
		{"malformed association", "{", "EOF"},
		{"unsafe events path", association(first, "../one.jsonl"), "local file"},
		{"missing events file", association(first, "absent.jsonl"), "no such file"},
	} {
		t.Run(row.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.Mkdir(filepath.Join(directory, "cases"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(directory, "configs.json"), "[]")
			writeFile(t, filepath.Join(directory, "go-cases.jsonl"), row.associations)
			writeFile(t, filepath.Join(directory, "cases", "one.jsonl"), string(captured))
			writeFile(t, filepath.Join(directory, "cases", "two.jsonl"), "{\"Action\":\"pass\",\"Test\":\"TestSecond\"}\n")
			var bep, records bytes.Buffer
			fmt.Fprintln(&bep, `{"id":{"targetConfigured":{"label":"//example:go_test"}},"configured":{"targetKind":"go_test rule"}}`)
			for _, id := range []citarget.ResultID{first, second} {
				var event bazelEvent
				event.ID.Result, event.Result.Status = &id, "PASSED"
				if err := json.NewEncoder(&bep).Encode(event); err != nil {
					t.Fatal(err)
				}
				if err := json.NewEncoder(&records).Encode(citarget.Record{ID: id, Status: "PASSED", Execution: "executed"}); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(directory, "bep.json"), bep.String())
			writeFile(t, filepath.Join(directory, "test-results.jsonl"), records.String())
			batches, err := readBazelResults(directory, "checks", otherSHA)
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) || batches != nil {
					t.Fatalf("invalid association gave %+v, %v; want %q", batches, err, row.want)
				}
				return
			}
			if err != nil || len(batches) != 1 || len(batches[0].Records) != 2 {
				t.Fatalf("Go associations gave %+v, %v", batches, err)
			}
			if !slices.Contains(batches[0].Records[0].Cases, citarget.Case{Name: "TestNested/fails", Status: "fail"}) ||
				!slices.Equal(batches[0].Records[1].Cases, []citarget.Case{{Name: "TestSecond", Status: "pass"}}) {
				t.Fatalf("Go case streams lost their own result identity: %+v", batches[0].Records)
			}
		})
	}
}

//ci:reads tools/bazelci/testdata/playwright-projects/report.json TestPlaywrightCasesKeepProjectsRetriesAndSkips reads the captured two-project runner report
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

func TestBazelTargetReportsUseDeclaredConfigurations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, want string
	}{
		{"plain", `[]`, ""},
		{"race", `["race"]`, "race"},
		{"natslive race", `["natslive","race"]`, "natslive race"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			fixture, err := filepath.Abs("testdata/recorded-run/envoy-client")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"bep.json", "test-results.jsonl", "testlogs"} {
				if err := os.Symlink(filepath.Join(fixture, name), filepath.Join(directory, name)); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(directory, "configs.json"), row.raw)
			batches, err := readBazelResults(directory, "any-unit-name", otherSHA)
			if err != nil {
				t.Fatal(err)
			}
			if len(batches) == 0 {
				t.Fatal("readable captured target results produced no report")
			}
			for _, batch := range batches {
				if batch.Configuration != row.want {
					t.Fatalf("declared flags %s give configuration %q, want %q", row.raw, batch.Configuration, row.want)
				}
				payload, err := json.Marshal(batch)
				if err != nil {
					t.Fatal(err)
				}
				var members map[string]json.RawMessage
				if err := json.Unmarshal(payload, &members); err != nil {
					t.Fatal(err)
				}
				if string(members["configuration"]) != fmt.Sprintf("%q", row.want) {
					t.Fatalf("report omits or changes the configuration member: %s", payload)
				}
			}
		})
	}
}

func TestBazelSelectionReportsEachDeclaredConfiguration(t *testing.T) {
	t.Parallel()
	path := "testdata/configured-selection.json"
	inputs, err := readSelectionFile(path, otherSHA)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"", "race", "natslive race"}
	if len(inputs) != len(want) {
		t.Fatalf("selection file produced %d reports, want three", len(inputs))
	}
	for index, input := range inputs {
		if input.Configuration != want[index] || input.Commit != otherSHA ||
			input.TestedTree != "1111111111111111111111111111111111111111" ||
			input.Base != "2222222222222222222222222222222222222222" {
			t.Fatalf("snapshot %d changed identity: %+v", index, input)
		}
		selected := index == 0
		if (len(input.Reached) == 1) != selected || (len(input.NotSelected) == 1) == selected {
			t.Fatalf("snapshot %d changed its explicit complement: %+v", index, input)
		}
	}
	stub := newStub(t)
	command := "env " + strings.Join(stub.env("store"), " ") + " " + stub.path
	var stdout, stderr bytes.Buffer
	if code := runBazelReports(bazelReport{selection: path, commit: otherSHA, project: "ACME", command: command}, &stdout, &stderr); code != 0 {
		t.Fatalf("selection reporter exited %d: %s", code, stderr.String())
	}
	calls := stub.calls(t)
	lines := parseLines(t, stdout.String())
	if len(calls) != 3 || len(lines) != 3 {
		t.Fatalf("three snapshots gave %d calls and %d outcomes: %s", len(calls), len(lines), stdout.String())
	}
	for index, call := range calls {
		if !slices.Equal(call.args, []string{"result", "--project", "ACME", "--bazel-selection-file", "-"}) {
			t.Fatalf("snapshot %d bypassed the dispatch transport: %v", index, call.args)
		}
		var sent map[string]json.RawMessage
		if err := json.Unmarshal([]byte(call.stdin), &sent); err != nil {
			t.Fatal(err)
		}
		if string(sent["configuration"]) != fmt.Sprintf("%q", want[index]) {
			t.Fatalf("snapshot %d sent another or absent configuration: %s", index, call.stdin)
		}
		// The relay sends the changes job's snapshot unchanged: its producer, which Dispatch reads the
		// check run of, goes as the snapshot named it.
		var producer map[string]any
		if err := json.Unmarshal(sent["producer"], &producer); err != nil || !maps.Equal(producer, map[string]any{"job": "changes", "check_run_id": 146500009991.0, "run_id": 47761148249.0, "run_attempt": 1.0}) {
			t.Fatalf("snapshot %d sent another or absent producer (%v): %s", index, err, call.stdin)
		}
		if lines[index].Check != fmt.Sprintf("Bazel selection configuration %q", want[index]) || lines[index].Outcome != "reported" {
			t.Fatalf("snapshot %d outcome does not name its configuration: %+v", index, lines[index])
		}
	}
}

func TestBazelSelectionRefusesIncompleteOrRepeatedSnapshots(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("testdata/configured-selection.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(fixture, &raw); err != nil {
		t.Fatal(err)
	}
	first := string(raw[0])
	// withFirst is the file of the first snapshot alone, with change made to its decoded members.
	withFirst := func(change func(map[string]any)) string {
		var snapshot map[string]any
		if err := json.Unmarshal(raw[0], &snapshot); err != nil {
			t.Fatal(err)
		}
		change(snapshot)
		encoded, err := json.Marshal([]any{snapshot})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	for _, row := range []struct {
		name, content, want string
		missing             bool
	}{
		{name: "missing", missing: true, want: "no such file"},
		{name: "malformed", content: `[{"configuration":`, want: "snapshot array"},
		{name: "empty file", content: "", want: "snapshot array"},
		{name: "empty array", content: `[]`, want: "at least one"},
		{name: "null array", content: `null`, want: "at least one"},
		{name: "single object", content: first, want: "snapshot array"},
		{name: "trailing JSON", content: string(fixture) + `{}`, want: "trailing"},
		{name: "repeated plain", content: "[" + first + "," + first + "]", want: `repeats configuration ""`},
		{name: "repeated normalized set", content: "[" + string(raw[2]) + "," + strings.Replace(string(raw[2]), `"natslive race"`, `"race natslive"`, 1) + "]", want: `repeats configuration "natslive race"`},
		{name: "absent configuration", content: "[" + strings.Replace(first, `"configuration": "",`, "", 1) + "]", want: "configuration member"},
		{name: "null configuration", content: "[" + strings.Replace(first, `"configuration": ""`, `"configuration": null`, 1) + "]", want: "configuration member"},
		{name: "malformed configuration", content: "[" + strings.Replace(first, `"configuration": ""`, `"configuration": []`, 1) + "]", want: "snapshot array"},
		{name: "missing tested tree", content: "[" + strings.Replace(first, `"tested_tree": "1111111111111111111111111111111111111111",`, "", 1) + "]", want: "tested_tree and exact base"},
		{name: "missing base", content: "[" + strings.Replace(first, `"base": "2222222222222222222222222222222222222222",`, "", 1) + "]", want: "tested_tree and exact base"},
		{name: "another head", content: "[" + strings.Replace(first, `"commit": ""`, `"commit": "3333333333333333333333333333333333333333"`, 1) + "]", want: "another head"},
		{name: "absent complement", content: "[" + strings.Replace(first, `"not_selected": []`, `"not_selected": null`, 1) + "]", want: "explicit universe"},
		{name: "overlapping complement", content: "[" + strings.Replace(first, `"not_selected": []`, `"not_selected": ["//example:checks_test"]`, 1) + "]", want: "overlap"},
		{name: "incomplete complement", content: "[" + strings.Replace(first, `"reached": ["//example:checks_test"]`, `"reached": []`, 1) + "]", want: "complete complement"},
		{name: "null producer", content: withFirst(func(snapshot map[string]any) { snapshot["producer"] = nil }), want: "names no producer check run"},
		{name: "producer with no check run", content: withFirst(func(snapshot map[string]any) { delete(snapshot["producer"].(map[string]any), "check_run_id") }), want: "names no producer check run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "selection.json")
			if !row.missing {
				writeFile(t, path, row.content)
			}
			inputs, err := readSelectionFile(path, otherSHA)
			if err == nil || !strings.Contains(err.Error(), row.want) || inputs != nil {
				t.Fatalf("invalid selection gave %+v, %v; want refusal containing %q", inputs, err, row.want)
			}
			var stdout, stderr bytes.Buffer
			code := runBazelReports(bazelReport{selection: path, commit: otherSHA, project: "ACME", command: "must-not-execute"}, &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 {
				t.Fatalf("invalid selection attempted reporting: exit %d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
		})
	}
}

//ci:reads packages/envoy-client/test/fixtures/ci-target-report/old-main-router-not-found.json TestBazelReportHTTPOutcomes reads the captured old-main router answer through the real dispatch CLI
//ci:reads packages/envoy-client/src/** TestBazelReportHTTPOutcomes executes the dispatch CLI's command modules
//ci:reads packages/contracts/src/** TestBazelReportHTTPOutcomes executes the dispatch CLI's shared contracts
//ci:reads packages/cipher-client/src/** TestBazelReportHTTPOutcomes executes the dispatch CLI's credential transport
//ci:reads packages/envoy-client/bin/dispatch.ts TestBazelReportHTTPOutcomes runs this checkout's real dispatch command as ci-report's child

func TestBazelReportHTTPOutcomes(t *testing.T) {
	binary := cmdtest.Build(t, "ci-report")
	entry, err := filepath.Abs("../../../envoy-client/bin/dispatch.ts")
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the real dispatch command: %v", err)
	}
	captured, err := os.ReadFile("../../../envoy-client/test/fixtures/ci-target-report/old-main-router-not-found.json")
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Status  int
		Headers map[string]string
		Body    string
	}
	if err := json.Unmarshal(captured, &capture); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct {
		kind string
		args []string
	}{
		{"ci-targets", []string{"--bazel-results", "testdata/recorded-run/envoy-client", "--unit", "envoy-client"}},
		{"ci-selections", []string{"--bazel-selection", "testdata/configured-selection.json"}},
	} {
		for _, answer := range []struct {
			name, prefix, body string
			status, exit       int
			skip               bool
		}{
			{name: "captured router refusal", status: capture.Status, body: capture.Body, skip: true},
			{name: "wrong base prefix", prefix: "/wrong-base", status: capture.Status, body: capture.Body, skip: true},
			{name: "resource refusal", status: 404, body: `{"code":"NOT_FOUND","error":"not found"}`, exit: 1},
			{name: "unacknowledged successful answer", status: 201, body: `{"id":"not-an-acknowledged-report"}`, exit: 1},
		} {
			t.Run(mode.kind+"/"+answer.name, func(t *testing.T) {
				token := "ci-report-http-" + mode.kind
				var mu sync.Mutex
				var requests []string
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					requests = append(requests, r.Method+" "+r.URL.EscapedPath())
					mu.Unlock()
					body, err := io.ReadAll(r.Body)
					if err != nil || !json.Valid(body) {
						t.Errorf("report POST did not carry complete JSON: %v", err)
					}
					if r.Header.Get("Authorization") != "DPoP "+token {
						t.Error("report POST did not carry its job credential")
					}
					if answer.skip {
						for name, value := range capture.Headers {
							w.Header().Set(name, value)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(answer.status)
					_, _ = io.WriteString(w, answer.body)
				}))
				_ = server.Listener.Close()
				server.Listener, err = testport.ListenLoopback()
				if err != nil {
					t.Fatal(err)
				}
				server.Start()
				t.Cleanup(server.Close)
				home := t.TempDir()
				args := slices.Concat(mode.args, []string{"--commit", otherSHA, "--project", "ACME", "--dispatch-cli", bun + " " + entry})
				cmd := reporter(binary, ".", nil, args...)
				cmd.Env = []string{
					"PATH=" + os.Getenv("PATH"), "HOME=" + home,
					"TMPDIR=" + os.TempDir(), "DISPATCH_STATE_DIR=" + home,
					"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
					"DISPATCH_URL=" + server.URL + answer.prefix,
					resultsToken + "=" + token,
				}
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				var exitError *exec.ExitError
				if err != nil && !errors.As(err, &exitError) {
					t.Fatal(err)
				}
				if code := cmd.ProcessState.ExitCode(); code != answer.exit {
					t.Fatalf("exit %d, want %d; stderr:\n%s", code, answer.exit, stderr.String())
				}
				lines := parseLines(t, stdout.String())
				if len(lines) == 0 {
					t.Fatalf("reporter printed no outcome: %s", stderr.String())
				}
				route := "POST " + answer.prefix + "/api/v1/projects/ACME/" + mode.kind
				for _, line := range lines {
					if line.ResultID != "" || line.Exit == nil || *line.Exit != answer.exit {
						t.Errorf("report was counted as stored or lost its exit: %+v", line)
					}
					if answer.skip {
						if line.Outcome != "not_reported" || !strings.Contains(line.Why, route) || !strings.Contains(line.Why, "404 NOT_FOUND") {
							t.Errorf("missing-route outcome must be not_reported and explain %q and 404 NOT_FOUND: %+v", route, line)
						}
						if strings.Contains(stdout.String()+stderr.String(), server.URL) {
							t.Error("missing-route notice leaked the server URL")
						}
					} else if line.Outcome != "failed" {
						t.Errorf("refused or unacknowledged report did not fail: %+v", line)
					}
				}
				if answer.skip {
					noticeFound := false
					for _, notice := range strings.Split(stderr.String(), "\n") {
						if strings.Contains(notice, "notice: ") && strings.Contains(notice, route) && strings.Contains(notice, "404 NOT_FOUND") {
							noticeFound = true
							break
						}
					}
					if !noticeFound {
						t.Errorf("missing-route notice must name %q and 404 NOT_FOUND: %s", route, stderr.String())
					}
				}
				mu.Lock()
				defer mu.Unlock()
				if len(requests) < len(lines) {
					t.Fatalf("%d report outcomes made only %d requests", len(lines), len(requests))
				}
				for _, request := range requests {
					if request != route {
						t.Errorf("unexpected request %q, want only %q", request, route)
					}
				}
				if strings.Contains(stdout.String()+stderr.String(), token) {
					t.Error("report outcome leaked its job credential")
				}
			})
		}
	}
}

func TestTargetBatchesKeepAtomicTargetsAndBounds(t *testing.T) {
	t.Parallel()
	record := func(label string, size int) citarget.Record {
		return citarget.Record{ID: citarget.ResultID{Label: label}, Cases: []citarget.Case{{Name: strings.Repeat("x", size), Status: "pass"}}}
	}
	input := citarget.TargetReportInput{Commit: otherSHA, Unit: "checks", Invocation: "one",
		Records:   []citarget.Record{record("//example:b", contracts.JSONRequestMaxBytes/2), record("//example:a", contracts.JSONRequestMaxBytes/2)},
		Summaries: []citarget.Summary{{Label: "//example:b"}, {Label: "//example:a"}}}
	batches, err := targetBatches(input)
	if err != nil || len(batches) != 2 {
		t.Fatalf("two atomic targets gave %d batches, %v", len(batches), err)
	}
	for index, label := range []string{"//example:a", "//example:b"} {
		batch := batches[index]
		if len(batch.Records) != 1 || len(batch.Summaries) != 1 || batch.Records[0].ID.Label != label || batch.Summaries[0].Label != label {
			t.Fatalf("batch %d split or reordered target %q: %+v", index, label, batch)
		}
		got, err := json.Marshal(batch)
		want, wantErr := json.Marshal(citarget.TargetReportInput{Commit: otherSHA, Unit: "checks", Invocation: "one",
			Records: []citarget.Record{record(label, contracts.JSONRequestMaxBytes/2)}, Summaries: []citarget.Summary{{Label: label}}})
		if err != nil || wantErr != nil || !bytes.Equal(got, want) || len(got) > contracts.JSONRequestMaxBytes {
			t.Fatalf("batch %d changed wire bytes or exceeded the bound: %v, %v, size %d", index, err, wantErr, len(got))
		}
	}
	batches[0].Records[0].ID.Label, batches[0].Summaries[0].Label = "changed", "changed"
	if batches[1].Records[0].ID.Label != "//example:b" || batches[1].Summaries[0].Label != "//example:b" {
		t.Fatal("separate batches share a backing array")
	}
	for _, preceding := range []bool{false, true} {
		oversized := input
		oversized.Summaries = nil
		oversized.Records = []citarget.Record{record("//example:z", contracts.JSONRequestMaxBytes)}
		if preceding {
			oversized.Records = append([]citarget.Record{record("//example:a", 0)}, oversized.Records...)
		}
		batches, err := targetBatches(oversized)
		if err == nil || len(batches) != 0 {
			t.Fatalf("oversized atomic target (preceding target %t) gave %+v, %v; want no batches and a refusal", preceding, batches, err)
		}
		for _, value := range []string{"//example:z", fmt.Sprint(contracts.JSONRequestMaxBytes), fmt.Sprint(citarget.MaxRecords)} {
			if !strings.Contains(err.Error(), value) {
				t.Errorf("oversized atomic target (preceding target %t) refusal %q omits %q", preceding, err, value)
			}
		}
	}
}
