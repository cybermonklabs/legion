package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestBazelReporterMatchesCapturedRecords(t *testing.T) {
	t.Parallel()
	configurations, err := os.ReadFile("testdata/recorded-run/envoy-client/configs.json")
	if err != nil || string(configurations) != "[]\n" {
		t.Fatalf("captured unit's declared flags give the plain set: %q, %v", configurations, err)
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
	command := "env CI_REPORT_STUB_DIR=" + stub.dir + " CI_REPORT_STUB_MODE=store " + stub.path
	var stdout, stderr bytes.Buffer
	if code := runBazelReports("", path, "", otherSHA, "ACME", command, &stdout, &stderr); code != 0 {
		t.Fatalf("selection reporter exited %d: %s", code, stderr.String())
	}
	calls := stub.calls(t)
	lines := parseLines(t, stdout.String())
	if len(calls) != 3 || len(lines) != 3 {
		t.Fatalf("three snapshots gave %d calls and %d outcomes: %s", len(calls), len(lines), stdout.String())
	}
	for index, call := range calls {
		if !slices.Equal(call.args, []string{"result", "--project", "ACME", "--bazel-selection-file", "-"}) {
			t.Fatalf("snapshot %d bypassed the existing transport: %v", index, call.args)
		}
		var sent map[string]json.RawMessage
		if err := json.Unmarshal([]byte(call.stdin), &sent); err != nil {
			t.Fatal(err)
		}
		if string(sent["configuration"]) != fmt.Sprintf("%q", want[index]) {
			t.Fatalf("snapshot %d sent another or absent configuration: %s", index, call.stdin)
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
			code := runBazelReports("", path, "", otherSHA, "ACME", "must-not-execute", &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 {
				t.Fatalf("invalid selection attempted reporting: exit %d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
		})
	}
}

//ci:reads packages/envoy-client/test/fixtures/ci-target-report/old-main-router-not-found.json TestBazelReportHTTPOutcomes reads the captured old-main router answer through the real dispatch CLI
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
