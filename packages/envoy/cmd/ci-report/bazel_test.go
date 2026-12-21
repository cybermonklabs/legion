package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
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

// update has TestBazelReporterMatchesCapturedRecords and
// TestBazelSelectionSendsEachSnapshotAsTheFileGivesIt write their golden files from the bodies the
// reporter sends, in place of comparing those bodies with them.
var update = flag.Bool("update", false, "write the golden report bodies of the Bazel tests (recordedTargetsGolden, selectionGolden) from what the reporter sends, in place of comparing with them")

// The recorded invocation, which testdata/recorded-bep/provenance.txt describes: its directory,
// whose base name is the invocation; the commit its run tested; the unit its leg reports; and the
// golden file of the bodies the reporter sends for it.
const (
	recordedInvocation    = "testdata/recorded-bep/ordinary"
	recordedCommit        = "3ad7b45f9eb3c90af44b9f9fa86bf99612afcbaa"
	recordedUnit          = "test-arm64-6"
	recordedTargetsGolden = "testdata/recorded-bep/ci-targets.golden.jsonl"
)

// selectionGolden is the golden file of the bodies the reporter sends for
// testdata/configured-selection.json at recordedCommit.
const selectionGolden = "testdata/configured-selection.golden.jsonl"

// lastMessageEvent is the event that ends a build event stream Bazel finished writing; a capture
// these tests write ends with it.
const lastMessageEvent = `{"id":{"buildMetrics":{}},"lastMessage":true,"buildMetrics":{}}` + "\n"

// bazelToken is the stand-in of the job's results credential in a Bazel-mode run: it reads as no
// JWT, so the reporter never renews it.
const bazelToken = "a-stand-in-of-the-job-results-token"

// stubRequest is what the Dispatch stub kept of one request.
type stubRequest struct {
	method, path, authorization, contentType, accept string
	body                                             []byte
}

// dispatchStub is a stand-in of Dispatch's report routes on a loopback port: answer answers each
// request, given its index among the requests the stub got, and the stub keeps each in order.
type dispatchStub struct {
	url string
	mu  sync.Mutex
	got []stubRequest
}

func newDispatchStub(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, index int)) *dispatchStub {
	t.Helper()
	s := &dispatchStub{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("the stub read no whole body: %v", err)
		}
		s.mu.Lock()
		index := len(s.got)
		s.got = append(s.got, stubRequest{method: r.Method, path: r.URL.EscapedPath(), authorization: r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"), accept: r.Header.Get("Accept"), body: body})
		s.mu.Unlock()
		answer(w, r, index)
	}))
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

// requests is each request the stub got, in order.
func (s *dispatchStub) requests() []stubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// storedAnswer answers a report as Dispatch's route answers one it stored: 201 with the id of the
// report's row, report-<n> for the nth request.
func storedAnswer(w http.ResponseWriter, _ *http.Request, index int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, `{"id":"report-%d"}`, index+1)
}

// bazelEnv is the getenv of a Bazel-mode run against the Dispatch at url, holding bazelToken, with
// the further variables of more, given as name and value.
func bazelEnv(url string, more ...string) func(string) string {
	values := map[string]string{dispatchURL: url, resultsToken: bazelToken}
	for index := 0; index+1 < len(more); index += 2 {
		values[more[index]] = more[index+1]
	}
	return func(name string) string { return values[name] }
}

// runBazel runs report in this process, over http.DefaultClient where it names no client, and
// answers what it did.
func runBazel(t *testing.T, report bazelReport) result {
	t.Helper()
	if report.client == nil {
		report.client = http.DefaultClient
	}
	var stdout, stderr bytes.Buffer
	code := runBazelReports(report, &stdout, &stderr)
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// invocationCopy is a new directory named name holding a link to each entry of the recorded
// invocation, so a test changes an entry of its own (replaceEntry) and no file of the fixture.
func invocationCopy(t *testing.T, name string) string {
	t.Helper()
	fixture, err := filepath.Abs(recordedInvocation)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(fixture)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Symlink(filepath.Join(fixture, entry.Name()), filepath.Join(directory, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

// replaceEntry puts content in place of the entry name of a directory invocationCopy made.
func replaceEntry(t *testing.T, directory, name, content string) {
	t.Helper()
	if err := os.Remove(filepath.Join(directory, name)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(directory, name), content)
}

// readFixture is the file at path.
func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// bodies is each request's body, one a line.
func bodies(requests []stubRequest) []byte {
	var joined bytes.Buffer
	for _, request := range requests {
		joined.Write(request.body)
		joined.WriteByte('\n')
	}
	return joined.Bytes()
}

// expectGolden compares got with the golden file at path, or, with -update, writes got there.
func expectGolden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *update {
		writeFile(t, path, string(got))
	}
	if want := readFixture(t, path); !bytes.Equal(got, want) {
		t.Errorf("the reporter sent bodies other than %s (run with -update to write it):\ngot:\n%s\nwant:\n%s", path, got, want)
	}
}

// TestBazelReporterMatchesCapturedRecords reads the recorded invocation, the leg test-arm64 6 of
// CI run 50543908335 with three results derived from recorded ones
// (testdata/recorded-bep/provenance.txt), and sends Dispatch one body whose bytes are the golden
// file's: a target that passed when it ran, one that failed, one reused from the local cache and
// one from the remote cache, one flaky (attempt 1 FAILED, attempt 2 PASSED, summary FLAKY), one
// that timed out, two with the external tag, cases from JUnit test.xml and from Go test2json
// events (a go_test's and a wrapper sh_test's), and no record of the test Bazel aborted. The body
// is read back member by member, so the golden file is no blind copy, and configs.json is the
// recorded started event's --config names.
func TestBazelReporterMatchesCapturedRecords(t *testing.T) {
	t.Parallel()
	var started struct {
		Started struct {
			OptionsDescription string `json:"optionsDescription"`
		} `json:"started"`
	}
	for event := range strings.Lines(string(readFixture(t, filepath.Join(recordedInvocation, "bep.json")))) {
		if strings.Contains(event, `"started"`) {
			if err := json.Unmarshal([]byte(event), &started); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	declared := []string{}
	for _, option := range strings.Fields(started.Started.OptionsDescription) {
		if name, found := strings.CutPrefix(option, "--config="); found {
			declared = append(declared, name)
		}
	}
	var configurations []string
	if err := json.Unmarshal(readFixture(t, filepath.Join(recordedInvocation, "configs.json")), &configurations); err != nil || !slices.Equal(configurations, declared) {
		t.Fatalf("configs.json holds %v (%v), and the recorded started event declares %v", configurations, err, declared)
	}

	stub := newDispatchStub(t, storedAnswer)
	got := runBazel(t, bazelReport{results: []string{recordedInvocation}, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)})
	if got.code != 0 {
		t.Errorf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
	}
	expectLines(t, got.stdout, []line{{Check: "Bazel report 1 of ordinary", Test: recordedUnit, Outcome: "reported", ResultID: "report-1"}})
	if want := "ci-report: " + recordedInvocation + ": Bazel posted no result of each test it aborted, so none of them is reported: //packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_host_test\n"; !strings.Contains(got.stderr, want) {
		t.Errorf("stderr does not name the aborted test (%q):\n%s", want, got.stderr)
	}
	if want := ", 1 aborted tests not reported\n"; !strings.Contains(got.stderr, want) {
		t.Errorf("the run's summary line does not count the aborted test (%q):\n%s", want, got.stderr)
	}
	requests := stub.requests()
	if len(requests) != 1 || requests[0].path != "/api/v2/projects/ACME/ci-targets" {
		t.Fatalf("the reporter made %d requests, %+v; want one POST of ci-targets", len(requests), requests)
	}
	expectGolden(t, recordedTargetsGolden, bodies(requests))

	var report citarget.TargetReportInput
	decoder := json.NewDecoder(bytes.NewReader(requests[0].body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		t.Fatal(err)
	}
	if report.Commit != recordedCommit || report.Unit != recordedUnit || report.Configuration != "" || report.Invocation != "ordinary" {
		t.Errorf("the report names commit %q, unit %q, configuration %q and invocation %q", report.Commit, report.Unit, report.Configuration, report.Invocation)
	}
	type attempt struct {
		label   string
		attempt int
	}
	records := map[attempt]citarget.Record{}
	for _, record := range report.Records {
		records[attempt{record.ID.Label, record.ID.Attempt}] = record
	}
	summaries := map[string]citarget.Summary{}
	for _, summary := range report.Summaries {
		summaries[summary.Label] = summary
	}
	for _, want := range []struct {
		name      string
		label     string
		attempt   int
		status    string
		execution string
		external  bool
		cases     int
		holds     []citarget.Case
		summary   string
		total     int
	}{
		{name: "a go_test that passed when it ran, cases from its Go events", label: "//packages/envoy/cmd/cipher-refgen:cipher-refgen_test", attempt: 1, status: "PASSED", execution: "executed", cases: 44,
			holds: []citarget.Case{{Name: "TestACallOfANameTwoDeclarationsShareIsRefused", Status: "pass"}}, summary: "PASSED", total: 1},
		{name: "a wrapper sh_test whose Go events give its cases", label: "//packages/envoy/internal/lint/headcuts:headcuts_test", attempt: 1, status: "PASSED", execution: "executed", cases: 2,
			holds: []citarget.Case{{Name: "TestAPlainCutOffTheListIsReported", Status: "pass"}}, summary: "PASSED", total: 1},
		{name: "an external sh_test with no Go events, cases from its JUnit", label: "//bazel/go/testdata/wrapped:pipeline_test", attempt: 1, status: "PASSED", execution: "executed", external: true, cases: 1,
			holds: []citarget.Case{{Name: "bazel/go/testdata/wrapped/pipeline_test_inner.TestTools / pipeline_test_inner / TestTools", Status: "pass"}}, summary: "PASSED", total: 1},
		{name: "a test that failed", label: "//packages/envoy:go_vet_linux", attempt: 1, status: "FAILED", execution: "executed", summary: "FAILED", total: 1},
		{name: "a test reused from the remote cache, cases from its JUnit", label: "//bazel/bun:git_index_deadline_test", attempt: 1, status: "PASSED", execution: "reused-remote", cases: 1, summary: "PASSED", total: 1},
		{name: "an external test that passed when it ran", label: "//packages/envoy-client:bun_test_dispatch_keyed_resend", attempt: 1, status: "PASSED", execution: "executed", external: true, cases: 2, summary: "PASSED", total: 1},
		{name: "a test reused from the local cache", label: "//bazel/tools:tool_lean_test", attempt: 1, status: "PASSED", execution: "reused-local", summary: "PASSED", total: 1},
		{name: "a flaky test's failed first attempt", label: "//scripts:control_live_conversation_send_order_case3", attempt: 1, status: "FAILED", execution: "executed", summary: "FLAKY", total: 2},
		{name: "a flaky test's passing second attempt", label: "//scripts:control_live_conversation_send_order_case3", attempt: 2, status: "PASSED", execution: "executed", summary: "FLAKY", total: 2},
		{name: "a test that timed out", label: "//bazel/sh:deadline_test", attempt: 1, status: "TIMEOUT", execution: "executed", summary: "TIMEOUT", total: 1},
	} {
		record, held := records[attempt{want.label, want.attempt}]
		delete(records, attempt{want.label, want.attempt})
		switch {
		case !held:
			t.Errorf("%s: the report holds no record of %s attempt %d", want.name, want.label, want.attempt)
		case record.Status != want.status || record.Execution != want.execution || slices.Contains(record.Tags, "external") != want.external || len(record.Cases) != want.cases:
			t.Errorf("%s: %s attempt %d reports status %q, execution %q, tags %v and %d cases; want %q, %q, external %t and %d cases",
				want.name, want.label, want.attempt, record.Status, record.Execution, record.Tags, len(record.Cases), want.status, want.execution, want.external, want.cases)
		}
		for _, test := range want.holds {
			if !slices.Contains(record.Cases, test) {
				t.Errorf("%s: %s reports no case %+v: %+v", want.name, want.label, test, record.Cases)
			}
		}
		if summary := summaries[want.label]; summary.Status != want.summary || summary.Total != want.total || summary.Runs != 1 || summary.Shards != 1 {
			t.Errorf("%s: %s's summary is %+v, want status %q with %d attempts in one run and one shard", want.name, want.label, summary, want.summary, want.total)
		}
	}
	for left := range records {
		t.Errorf("the report holds a record no row names: %+v", left)
	}
	if _, held := summaries["//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_host_test"]; held || len(summaries) != 9 {
		t.Errorf("the report holds %d summaries, %v; want the nine of the tests Bazel did not abort", len(summaries), slices.Sorted(maps.Keys(summaries)))
	}
}

func TestBazelReporterWithholdsUnreadableTargetWithoutChangingSelection(t *testing.T) {
	t.Parallel()
	t.Run("a withheld Go test remains reached", testWithheldGoTargetRemainsReached)

	const bad = "//example:fault_test"
	const goOutput = "test.outputs/go-test.jsonl"
	const playwrightOutput = "test.outputs/playwright-report.json"
	const playwright = `{"suites":[{"title":"example.spec.ts","specs":[{"title":"checks the result","tests":[{"projectName":"example","results":[{"status":"passed"}]}]}]}]}`
	const association = `{"id":{"label":"//example:fault_test","configuration":{"id":"cfg"},"run":1,"shard":1,"attempt":1},"events":"events.jsonl"}` + "\n"
	type output struct {
		name, body string
		missing    bool
	}
	healthy := map[string]string{"//example:healthy_a_test": "PASSED", "//example:healthy_b_test": "PASSED"}
	for _, row := range []struct {
		name, why, kind, index, fixture string
		output                          output
		badBEP, missingRecord, badIndex bool
		oversized                       bool
		resultStatuses                  []string
		summaryStatus                   string
	}{
		{name: "case-bearing log has no stream", why: "case-bearing runner output has no recognized structured case report",
			output: output{name: "test.log", body: "=== RUN   TestHidden\n"}},
		{name: "failed target with no case stream", why: "case-bearing runner output has no recognized structured case report",
			output: output{name: "test.log", body: "=== RUN   TestHidden\n"}, resultStatuses: []string{"FAILED"}, summaryStatus: "FAILED"},
		{name: "timed-out target with missing test log", why: "read test.log",
			output: output{name: "test.log", missing: true}, resultStatuses: []string{"TIMEOUT"}, summaryStatus: "TIMEOUT"},
		{name: "flaky target with unreadable retry cases keeps its failed attempt", why: "case-bearing runner output has no recognized structured case report",
			output: output{name: "test.log", body: "=== RUN   TestHidden\n"}, resultStatuses: []string{"FAILED", "PASSED"}, summaryStatus: "FLAKY"},
		{name: "empty harness stream", why: "empty Go", output: output{name: goOutput}},
		{name: "empty associated stream", why: "empty Go", kind: "go_test rule", index: association},
		{name: "empty Playwright stream", why: "malformed Playwright JSON", output: output{name: playwrightOutput}},
		{name: "empty JUnit stream", why: "malformed JUnit XML", output: output{name: "test.xml"}},
		{name: "malformed stream", why: "malformed Go test events", output: output{name: goOutput, body: `{"Action":`}},
		{name: "missing test log", why: "read test.log", output: output{name: "test.log", missing: true}},
		{name: "missing associated stream", why: "no such file", kind: "go_test rule", index: association, output: output{missing: true}},
		{name: "nameless JUnit case", why: "JUnit case has no exact identity", output: output{name: "test.xml", body: `<testsuite><testcase classname="a"/></testsuite>`}},
		{name: "unknown Go action", why: `unknown Go test action "mystery"`,
			output: output{name: goOutput, body: `{"Package":"example/pkg","Test":"TestUnknown","Action":"mystery"}`}},
		{name: "unknown Go action without a case", why: `unknown Go test action "mystery"`,
			output: output{name: goOutput, body: `{"Package":"example/pkg","Action":"mystery"}`}},
		{name: "Go test has no association", why: "no case stream for this Go TestResult identity", kind: "go_test rule"},
		{name: "target exceeds batch bound", why: "atomic batch bound",
			output: output{name: goOutput}, oversized: true},
		{name: "malformed build events", why: "malformed or partial Bazel build events", badBEP: true},
		{name: "incomplete per-result capture", why: "incomplete capture", missingRecord: true},
		{name: "malformed shared index", why: "malformed Go result/case association", index: "{", badIndex: true},
		{name: "shared index entry lacks its identity", why: "malformed Go result/case association", index: `{"events":"events.jsonl"}`, badIndex: true},
		// Artifact bazel-bep-test-arm64-4: https://github.com/cybermonklabs/legion/actions/runs/50793476638
		{name: "recorded arm64 leg 4", why: "case-bearing runner output has no recognized structured case report",
			fixture: "testdata/recorded-leg4/ordinary"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			directory, unit, commit := row.fixture, "test-arm64-4", "00cb4c43060d05ba0efdead67b2947a3a7eaf28c"
			unknownTarget, want := bad, healthy
			if directory != "" {
				unknownTarget = "//.github/actions/setup-bazel:remote_cache_test"
				want = map[string]string{"//.github/scripts:check_ci_tools": "PASSED", "//.github/scripts:workflow_expressions_test": "FAILED"}
			} else {
				directory = t.TempDir()
				var bep, records strings.Builder
				addTarget := func(label, kind string, out output, statuses []string, summaryStatus string) {
					if len(statuses) == 0 {
						statuses, summaryStatus = []string{"PASSED"}, "PASSED"
					}
					if kind == "" {
						kind = "sh_test rule"
					}
					fmt.Fprintf(&bep, `{"id":{"targetConfigured":{"label":%q}},"configured":{"targetKind":%q}}`+"\n", label, kind)
					for i, status := range statuses {
						id := fmt.Sprintf(`{"label":%q,"configuration":{"id":"cfg"},"run":1,"shard":1,"attempt":%d}`, label, i+1)
						attemptOutput := out
						if i < len(statuses)-1 {
							attemptOutput = output{name: playwrightOutput, body: playwright}
						}
						outputs := "[]"
						if attemptOutput.name != "" {
							_, target, _ := strings.Cut(label, ":")
							rel := fmt.Sprintf("example/%s/attempt-%d/%s", target, i+1, attemptOutput.name)
							outputs = fmt.Sprintf(`[{"name":%q,"uri":%q}]`, attemptOutput.name, "file:///captured/testlogs/"+rel)
							if !attemptOutput.missing {
								path := filepath.Join(directory, "testlogs", rel)
								if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
									t.Fatal(err)
								}
								writeFile(t, path, attemptOutput.body)
							}
						}
						fmt.Fprintf(&bep, `{"id":{"testResult":%s},"testResult":{"status":%q,"testActionOutput":%s}}`+"\n", id, status, outputs)
						if label != bad || !row.missingRecord {
							fmt.Fprintf(&records, `{"id":%s,"status":%q}`+"\n", id, status)
						}
					}
					fmt.Fprintf(&bep, `{"id":{"testSummary":{"label":%q,"configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":%q,"totalRunCount":%d}}`+"\n", label, summaryStatus, len(statuses))
				}
				out := row.output
				if row.badBEP || row.missingRecord || row.badIndex {
					unknownTarget, want = "", nil
					out = output{name: playwrightOutput, body: playwright}
				} else if row.oversized {
					out.body = `{"Package":"example/pkg","Test":"` + strings.Repeat("x", contracts.JSONRequestMaxBytes) + `","Action":"pass"}`
				}
				addTarget("//example:healthy_a_test", "", output{name: playwrightOutput, body: playwright}, nil, "")
				addTarget(bad, row.kind, out, row.resultStatuses, row.summaryStatus)
				addTarget("//example:healthy_b_test", "", output{name: playwrightOutput, body: playwright}, nil, "")
				if row.badBEP {
					bep.WriteString("{\n")
				}
				bep.WriteString(lastMessageEvent)
				writeFile(t, filepath.Join(directory, "bep.json"), bep.String())
				writeFile(t, filepath.Join(directory, "test-results.jsonl"), records.String())
				writeFile(t, filepath.Join(directory, "configs.json"), `["ci"]`)
				if row.index != "" {
					writeFile(t, filepath.Join(directory, "go-cases.jsonl"), row.index)
				}
				if row.index == association && !out.missing {
					if err := os.Mkdir(filepath.Join(directory, "cases"), 0o755); err != nil {
						t.Fatal(err)
					}
					writeFile(t, filepath.Join(directory, "cases", "events.jsonl"), " \n")
				}
			}
			assertBazelWithholding(t, directory, unit, commit, unknownTarget, row.why, want, row.resultStatuses, row.summaryStatus)
		})
	}
}

func assertBazelWithholding(t *testing.T, directory, unit, commit, unknownTarget, why string, want map[string]string, wantAttempts []string, wantSummary string) {
	t.Helper()
	stub := newDispatchStub(t, storedAnswer)
	got := runBazel(t, bazelReport{results: []string{directory}, unit: unit, commit: commit, project: "ACME", getenv: bazelEnv(stub.url)})
	check := "Bazel report of " + filepath.Base(directory)
	outcomes, posts := 1, 0
	if unknownTarget != "" {
		check = "Bazel target " + unknownTarget + " of " + filepath.Base(directory)
		outcomes, posts = 2, 1
	}
	lines, requests := parseLines(t, got.stdout), stub.requests()
	if got.code != 1 || len(lines) != outcomes || len(requests) != posts {
		t.Fatalf("exit %d with %d lines and %d posts, want exit 1 with %d lines and %d posts:\n%s%s", got.code, len(lines), len(requests), outcomes, posts, got.stdout, got.stderr)
	}
	unknown := lines[0]
	if unknown.Outcome != "unknown" || unknown.Check != check || unknown.ResultID != "" ||
		!strings.HasPrefix(unknown.Why, "UNKNOWN: ") || !strings.Contains(unknown.Why, why) ||
		(unknownTarget != "" && !strings.Contains(unknown.Why, unknownTarget)) {
		t.Errorf("want UNKNOWN for %s about %q; got %+v", check, why, unknown)
	}
	if posts == 0 {
		return
	}
	if lines[1].Outcome != "reported" || lines[1].ResultID != "report-1" ||
		requests[0].method != http.MethodPost || requests[0].path != "/api/v2/projects/ACME/ci-targets" {
		t.Fatalf("no confirmed target post:\n%s", got.stdout)
	}
	var report citarget.TargetReportInput
	if err := json.Unmarshal(requests[0].body, &report); err != nil {
		t.Fatal(err)
	}
	if err := citarget.ValidateReport(report.Records, report.Summaries); err != nil {
		t.Fatalf("receiver would refuse the target report: %v", err)
	}
	var attempts []string
	var summaryCount int
	records, summaries := make(map[string]string), make(map[string]string)
	for _, record := range report.Records {
		if len(wantAttempts) > 0 && record.ID.Label == unknownTarget {
			if record.ID.Attempt != len(attempts)+1 || record.Cases == nil || len(record.Cases) != 0 {
				t.Errorf("want attempt %d with an empty cases array; got %+v", len(attempts)+1, record)
			}
			attempts = append(attempts, record.Status)
			continue
		}
		records[record.ID.Label] = record.Status
	}
	for _, summary := range report.Summaries {
		if len(wantAttempts) > 0 && summary.Label == unknownTarget {
			summaryCount++
			if summary.Status != wantSummary || summary.Total != len(wantAttempts) {
				t.Errorf("want summary status %q and %d attempts, got %+v", wantSummary, len(wantAttempts), summary)
			}
			continue
		}
		summaries[summary.Label] = summary.Status
	}
	if len(wantAttempts) > 0 && (summaryCount != 1 || !slices.Equal(attempts, wantAttempts) || !strings.Contains(unknown.Why, "report omits its cases")) {
		t.Errorf("%s: got %v and %d summaries, want %v and one summary alongside the unknown cases; line: %+v", unknownTarget, attempts, summaryCount, wantAttempts, unknown)
	}
	if len(report.Records) != len(want)+len(wantAttempts) || len(report.Summaries) != len(want)+summaryCount ||
		!maps.Equal(records, want) || !maps.Equal(summaries, want) {
		t.Errorf("posted records %v and summaries %v; want exactly %v in each", records, summaries, want)
	}
}

func testWithheldGoTargetRemainsReached(t *testing.T) {
	const withheld = "//packages/envoy/cmd/cipher-refgen:cipher-refgen_test"
	const outside = "//example:not_selected_test"
	directory := invocationCopy(t, "ordinary")
	associations := string(readFixture(t, filepath.Join(directory, "go-cases.jsonl")))
	var remaining strings.Builder
	removed := 0
	for entry := range strings.Lines(associations) {
		if strings.Contains(entry, withheld) {
			removed++
		} else {
			remaining.WriteString(entry)
		}
	}
	if removed != 1 {
		t.Fatalf("removed %d associations for %s, want 1", removed, withheld)
	}
	replaceEntry(t, directory, "go-cases.jsonl", remaining.String())

	stub := newDispatchStub(t, storedAnswer)
	given := bazelReport{results: []string{directory}, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)}
	got := runBazel(t, given)
	if got.code != 1 {
		t.Errorf("exit %d, want 1; stderr:\n%s", got.code, got.stderr)
	}
	lines := parseLines(t, got.stdout)
	if len(lines) != 2 || lines[0].Outcome != "unknown" || !strings.Contains(lines[0].Check, withheld) ||
		!strings.Contains(lines[0].Why, withheld+" run 1 shard 1 attempt 1") || lines[0].ResultID != "" || lines[1].Outcome != "reported" {
		t.Errorf("want a named unknown and a stored report; stdout:\n%s", got.stdout)
	}
	requests := stub.requests()
	if len(requests) != 1 || requests[0].path != "/api/v2/projects/ACME/ci-targets" {
		t.Fatalf("want one target report; got %d requests", len(requests))
	}
	var report citarget.TargetReportInput
	if err := json.Unmarshal(requests[0].body, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Records) != 9 || slices.ContainsFunc(report.Records, func(r citarget.Record) bool { return r.ID.Label == withheld }) {
		t.Errorf("want the other nine attempts and none of %s; got %+v", withheld, report.Records)
	}
	if len(report.Summaries) != 8 || slices.ContainsFunc(report.Summaries, func(s citarget.Summary) bool { return s.Label == withheld }) {
		t.Errorf("want the other eight summaries and none of %s; got %+v", withheld, report.Summaries)
	}

	snapshot := filepath.Join(t.TempDir(), "selection.json")
	writeFile(t, snapshot, fmt.Sprintf(`[{"commit":"","tested_tree":"%s","base":"%s","configuration":"",
		"universe":[{"label":%q,"tags":[]},{"label":%q,"tags":[]}],"reached":[%q],"not_selected":[%q],
		"producer":{"job":"targets","check_run_id":97,"run_id":46000000001,"run_attempt":2}}]`, recordedCommit, otherSHA, withheld, outside, withheld, outside))
	got = runBazel(t, bazelReport{selection: snapshot, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)})
	requests = stub.requests()
	if got.code != 0 || len(requests) != 2 || requests[1].path != "/api/v2/projects/ACME/ci-selections" {
		t.Fatalf("want one selection after the target report; exit %d, %d requests:\n%s", got.code, len(requests), got.stderr)
	}
	var selection citarget.SelectionReportInput
	if err := json.Unmarshal(requests[1].body, &selection); err != nil {
		t.Fatal(err)
	}
	if selection.Commit != report.Commit || !slices.Equal(selection.Reached, []string{withheld}) || !slices.Equal(selection.NotSelected, []string{outside}) {
		t.Errorf("selection must still name %s as reached and %s as not selected at %s: %+v", withheld, outside, report.Commit, selection)
	}
}

// TestBazelReporterNeverPassesAnUnreadableInvocation gives the reporter an invocation directory
// from which no whole report can be read: it prints one line with outcome unknown that names the
// directory and the cause, sends nothing of it, and exits 1, alone or beside the recorded
// invocation, which still sends its report.
func TestBazelReporterNeverPassesAnUnreadableInvocation(t *testing.T) {
	t.Parallel()
	events := string(readFixture(t, filepath.Join(recordedInvocation, "bep.json")))
	lastEvent := events[strings.LastIndex(strings.TrimSuffix(events, "\n"), "\n")+1:]
	if !strings.Contains(lastEvent, `"lastMessage":true`) {
		t.Fatal("the recorded build events end with no last message")
	}
	withoutLast := strings.TrimSuffix(events, lastEvent)
	records := string(readFixture(t, filepath.Join(recordedInvocation, "test-results.jsonl")))
	firstRecord, _, _ := strings.Cut(records, "\n")
	for _, row := range []struct {
		name, why string
		capture   func(t *testing.T, directory string)
	}{
		{name: "no bep.json", why: "UNKNOWN: %s holds no build events, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				if err := os.Remove(filepath.Join(directory, "bep.json")); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "no directory", why: "UNKNOWN: %s holds no build events, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				if err := os.RemoveAll(directory); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a last line cut short", why: "UNKNOWN: %s: malformed or partial Bazel build events: unexpected EOF, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "bep.json", events[:len(events)-40])
			}},
		{name: "no last message", why: "UNKNOWN: %s: partial Bazel build events: the stream ends before its last message, so Bazel did not finish writing it, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "bep.json", withoutLast)
			}},
		{name: "an event after the last message", why: "UNKNOWN: %s: malformed Bazel build events: an event follows the stream's last message, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "bep.json", events+lastMessageEvent)
			}},
		{name: "no test result", why: "UNKNOWN: %s: the invocation reported no test result, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "bep.json", lastMessageEvent)
				replaceEntry(t, directory, "test-results.jsonl", "")
			}},
		{name: "a summary with no test result", why: "UNKNOWN: %s: Bazel summarizes //example:checks_test with no test result of it, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "bep.json", `{"id":{"testSummary":{"label":"//example:checks_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"PASSED"}}`+"\n"+lastMessageEvent)
				replaceEntry(t, directory, "test-results.jsonl", "")
				replaceEntry(t, directory, "configs.json", `["ci"]`)
			}},
		{name: "a record that disagrees with BEP", why: "UNKNOWN: %s: per-result record disagrees with Bazel for //bazel/bun:git_index_deadline_test, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "test-results.jsonl", strings.Replace(records, firstRecord, strings.Replace(firstRecord, `"status":"PASSED"`, `"status":"FAILED"`, 1), 1))
			}},
		{name: "a result the capture left out", why: "UNKNOWN: %s: per-result capture holds 9 identities, but BEP holds 10; incomplete capture, so no target of this invocation is reported",
			capture: func(t *testing.T, directory string) {
				replaceEntry(t, directory, "test-results.jsonl", strings.TrimPrefix(records, firstRecord+"\n"))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, beside := range []bool{false, true} {
				directory := invocationCopy(t, "fresh")
				row.capture(t, directory)
				stub := newDispatchStub(t, storedAnswer)
				dirs := []string{directory}
				want := []line{{Check: "Bazel report of fresh", Test: recordedUnit, Outcome: "unknown", Why: fmt.Sprintf(row.why, directory)}}
				if beside {
					dirs = append(dirs, recordedInvocation)
					want = append(want, line{Check: "Bazel report 1 of ordinary", Test: recordedUnit, Outcome: "reported", ResultID: "report-1"})
				}
				got := runBazel(t, bazelReport{results: dirs, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)})
				expectLines(t, got.stdout, want)
				requests := stub.requests()
				if got.code != 1 || len(requests) != len(dirs)-1 {
					t.Errorf("beside the recorded invocation %t: exit %d after %d requests, want exit 1 after %d; stderr:\n%s", beside, got.code, len(requests), len(dirs)-1, got.stderr)
				}
				if beside && len(requests) == 1 && !bytes.Equal(bodies(requests), readFixture(t, recordedTargetsGolden)) {
					t.Errorf("the recorded invocation beside the unreadable one sent another body:\n%s", requests[0].body)
				}
			}
		})
	}
}

// TestBazelReporterLeavesOutATargetTheTestFiltersSkipped gives the reporter the recorded invocation
// with a test target the run's test filters left out, as a pull request's leg leaves out a long or
// an external test (ci-leg.sh's fast filters): Bazel built it and posted its targetConfigured and
// targetCompleted events, and no test result or summary of it (testdata/filtered-target, captured
// from Bazel). The reporter sends the recorded report unchanged and exits 0: the target holds no
// row, so Dispatch reads no result for it, never a pass. The control: the same target with a summary
// Bazel posted and no result is UNKNOWN, so the reporter did read the target's events.
func TestBazelReporterLeavesOutATargetTheTestFiltersSkipped(t *testing.T) {
	t.Parallel()
	filtered := string(readFixture(t, "testdata/filtered-target/events.jsonl"))
	if !strings.Contains(filtered, `"targetCompleted"`) || strings.Contains(filtered, `"testResult"`) || strings.Contains(filtered, `"testSummary"`) {
		t.Fatal("the captured events of the filtered target are not its targetConfigured and targetCompleted alone")
	}
	events := string(readFixture(t, filepath.Join(recordedInvocation, "bep.json")))
	lastEvent := events[strings.LastIndex(strings.TrimSuffix(events, "\n"), "\n")+1:]
	if strings.Contains(events, "//bazel/sh:test_path_test") {
		t.Fatal("the recorded invocation already names the filtered target")
	}
	summary := `{"id":{"testSummary":{"label":"//bazel/sh:test_path_test","configuration":{"id":"bd83b514ba35aad3d5094c8a0ebb14f050b1f7aa1194f1949bd24e86821350ad"}}},"testSummary":{"overallStatus":"PASSED"}}` + "\n"
	for _, row := range []struct {
		name, added string
		want        line
		code        int
	}{
		{name: "filtered", added: filtered, code: 0,
			want: line{Check: "Bazel report 1 of ordinary", Test: recordedUnit, Outcome: "reported", ResultID: "report-1"}},
		{name: "summarized with no result", added: filtered + summary, code: 1,
			want: line{Check: "Bazel report of ordinary", Test: recordedUnit, Outcome: "unknown",
				Why: "UNKNOWN: %s: Bazel summarizes //bazel/sh:test_path_test with no test result of it, so no target of this invocation is reported"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			directory := invocationCopy(t, "ordinary")
			replaceEntry(t, directory, "bep.json", strings.TrimSuffix(events, lastEvent)+row.added+lastEvent)
			stub := newDispatchStub(t, storedAnswer)
			got := runBazel(t, bazelReport{results: []string{directory}, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)})
			want := row.want
			if want.Why != "" {
				want.Why = fmt.Sprintf(want.Why, directory)
			}
			expectLines(t, got.stdout, []line{want})
			requests := stub.requests()
			if got.code != row.code {
				t.Errorf("exit %d after %d requests, want %d; stderr:\n%s", got.code, len(requests), row.code, got.stderr)
			}
			if row.code == 0 && (len(requests) != 1 || !bytes.Equal(bodies(requests), readFixture(t, recordedTargetsGolden))) {
				t.Errorf("the invocation with a filtered target sent %d requests, not the recorded report alone:\n%s", len(requests), bodies(requests))
			}
		})
	}
}

// TestBazelTargetReportsUseDeclaredConfigurations reads the recorded invocation with each declared
// --config set: the report's configuration is the set less ci, sorted, as citarget.ConfigurationKey
// writes it, in the batch and in its JSON member.
func TestBazelTargetReportsUseDeclaredConfigurations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw, want string
	}{
		{`["ci"]`, ""},
		{`["ci","race"]`, "race"},
		{`["race","ci","natslive"]`, "natslive race"},
	} {
		t.Run(row.raw, func(t *testing.T) {
			t.Parallel()
			directory := invocationCopy(t, "ordinary")
			replaceEntry(t, directory, "configs.json", row.raw)
			loaded, err := readBazelResults(directory, recordedUnit, recordedCommit, nil)
			batches := loaded.batches
			if err != nil || len(batches) == 0 {
				t.Fatalf("the recorded invocation gave %d batches, %v", len(batches), err)
			}
			for _, batch := range batches {
				payload, err := json.Marshal(batch)
				if err != nil {
					t.Fatal(err)
				}
				var members map[string]json.RawMessage
				if err := json.Unmarshal(payload, &members); err != nil {
					t.Fatal(err)
				}
				if batch.Configuration != row.want || string(members["configuration"]) != fmt.Sprintf("%q", row.want) {
					t.Fatalf("declared flags %s give configuration %q, member %s; want %q", row.raw, batch.Configuration, members["configuration"], row.want)
				}
			}
		})
	}
}

// TestBazelSelectionSendsEachSnapshotAsTheFileGivesIt sends the three snapshots of
// testdata/configured-selection.json: each body is the golden file's, its commit --commit, and its
// base, reached, not_selected (the targets outside reached, as the selector listed them) and
// producer as the file gives them.
func TestBazelSelectionSendsEachSnapshotAsTheFileGivesIt(t *testing.T) {
	t.Parallel()
	const path = "testdata/configured-selection.json"
	stub := newDispatchStub(t, storedAnswer)
	got := runBazel(t, bazelReport{selection: path, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)})
	configurations := []string{"", "race", "natslive race"}
	var want []line
	for index, configuration := range configurations {
		want = append(want, line{Check: fmt.Sprintf("Bazel selection configuration %q", configuration), Outcome: "reported", ResultID: fmt.Sprintf("report-%d", index+1)})
	}
	expectLines(t, got.stdout, want)
	requests := stub.requests()
	if got.code != 0 || len(requests) != 3 {
		t.Fatalf("exit %d after %d requests, want exit 0 after three; stderr:\n%s", got.code, len(requests), got.stderr)
	}
	expectGolden(t, selectionGolden, bodies(requests))
	var snapshots []map[string]json.RawMessage
	if err := json.Unmarshal(readFixture(t, path), &snapshots); err != nil {
		t.Fatal(err)
	}
	for index, request := range requests {
		var sent map[string]json.RawMessage
		if err := json.Unmarshal(request.body, &sent); err != nil {
			t.Fatal(err)
		}
		if request.path != "/api/v2/projects/ACME/ci-selections" || string(sent["commit"]) != fmt.Sprintf("%q", recordedCommit) || string(sent["configuration"]) != fmt.Sprintf("%q", configurations[index]) {
			t.Errorf("snapshot %d went to %s naming commit %s and configuration %s", index, request.path, sent["commit"], sent["configuration"])
		}
		for _, member := range []string{"tested_tree", "base", "universe", "reached", "not_selected", "producer"} {
			var given, sentValue any
			if json.Unmarshal(snapshots[index][member], &given) != nil || json.Unmarshal(sent[member], &sentValue) != nil || fmt.Sprint(given) != fmt.Sprint(sentValue) {
				t.Errorf("snapshot %d sent %s %s, the file gives %s", index, member, sent[member], snapshots[index][member])
			}
		}
	}
}

func TestStagingBazelReportsNameEachMember(t *testing.T) {
	invocation := invocationCopy(t, "staging")
	type member struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	}
	want := []member{{30, strings.Repeat("a", 40)}, {12, strings.Repeat("b", 64)}}
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "selection base")
	base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf(
		"staging\n\nMerge-bot-member: #30 %s\nMerge-bot-member: #12 %s", want[0].Head, want[1].Head))
	commit := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "checkout is not the staging commit")
	selection := filepath.Join(repo, "selection.json")
	writeFile(t, selection, fmt.Sprintf(`[{
		"tested_tree": %q, "base": %q, "configuration": "",
		"universe": [{"label":"//x:y","tags":[]},{"label":"//x:z","tags":[]}],
		"reached": ["//x:y"], "not_selected": ["//x:z"],
		"producer": {"job":"targets","check_run_id":97,"run_id":41,"run_attempt":1}
	}]`, commit, base))
	t.Chdir(repo)
	const ref = "refs/heads/automation/merge-bot/019b0420-1234-7123-8123-123456789abc/1"
	type refusalCase struct {
		code, ambiguity     string
		status, calls, exit int
	}
	refusals := []refusalCase{
		{"BROKER_TOKEN_RATE_LIMITED", "", http.StatusTooManyRequests, 2, 0},
		{"BROKER_UNAVAILABLE", "", http.StatusServiceUnavailable, 2, 0},
		{"", "", http.StatusServiceUnavailable, 1, 1},
		{"", "", http.StatusBadGateway, 1, 1},
		{"", "", http.StatusGatewayTimeout, 1, 1},
	}
	for _, code := range []string{"CHECK_RUN_UNREADABLE", "WORKFLOW_UNREADABLE", "REPOSITORY_IDS_UNREADABLE", "DEFAULT_BRANCH_UNREADABLE"} {
		refusals = append(refusals,
			refusalCase{code, "", http.StatusServiceUnavailable, 2, 0},
			refusalCase{code, "proxy_error", http.StatusServiceUnavailable, 1, 1},
			refusalCase{code, "forwarding_unknown", http.StatusServiceUnavailable, 1, 1},
			refusalCase{code, "stored_id", http.StatusServiceUnavailable, 1, 1},
		)
	}
	for _, row := range []struct {
		route  string
		report bazelReport
	}{
		{"ci-targets", bazelReport{results: []string{invocation}, unit: recordedUnit}},
		{"ci-selections", bazelReport{selection: selection}},
	} {
		for _, emit := range []string{"", "true"} {
			t.Run(row.route+"/members="+emit, func(t *testing.T) {
				stub := newDispatchStub(t, storedAnswer)
				report := row.report
				report.commit, report.project = commit, "ACME"
				report.getenv = bazelEnv(stub.url, "GITHUB_EVENT_NAME", "push", "GITHUB_REF", ref, "DISPATCH_STAGING_MEMBERS", emit)
				got := runBazel(t, report)
				requests := stub.requests()
				if got.code != 0 || len(requests) != 1 {
					t.Fatalf("exit %d after %d requests, want exit 0 after one request; stderr:\n%s", got.code, len(requests), got.stderr)
				}
				request := requests[0]
				var sent struct {
					Commit     string   `json:"commit"`
					TestedTree string   `json:"tested_tree"`
					Base       string   `json:"base"`
					Reached    []string `json:"reached"`
					Members    []member `json:"members"`
				}
				if err := json.Unmarshal(request.body, &sent); err != nil {
					t.Fatal(err)
				}
				want := want
				if emit == "" {
					want = nil
				}
				if request.path != "/api/v2/projects/ACME/"+row.route || sent.Commit != commit || !slices.Equal(sent.Members, want) {
					t.Errorf("%s wrote commit %q, members %+v; want %q, %+v", request.path, sent.Commit, sent.Members, commit, want)
				}
				if report.selection != "" && (sent.TestedTree != commit || sent.Base != base || !slices.Equal(sent.Reached, []string{"//x:y"})) {
					t.Errorf("relay changed the selected tree, base or reached targets: %+v", sent)
				}
			})
		}
		for _, tc := range refusals {
			name := fmt.Sprintf("%s/post-%d-%s", row.route, tc.status, tc.code)
			if tc.ambiguity != "" {
				name += "/" + tc.ambiguity
			}
			t.Run(name, func(t *testing.T) {
				stub := newDispatchStub(t, func(w http.ResponseWriter, r *http.Request, index int) {
					if index == 0 {
						w.Header().Set("Retry-After", "0")
						if tc.code != "" {
							var id string
							switch tc.ambiguity {
							case "proxy_error":
								w.Header().Set(proxyCodeHeader, "UNAVAILABLE")
							case "forwarding_unknown":
								w.Header().Set(proxyForwardedHeader, "unknown")
							case "stored_id":
								id = "already-stored"
							}
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(tc.status)
							_, _ = fmt.Fprintf(w, `{"code":%q,"error":"rejected before writing","id":%q}`, tc.code, id)
							return
						}
						http.Error(w, http.StatusText(tc.status), tc.status)
						return
					}
					storedAnswer(w, r, index)
				})
				report := row.report
				report.commit, report.project = commit, "ACME"
				report.getenv = bazelEnv(stub.url, "GITHUB_EVENT_NAME", "push", "GITHUB_REF", ref, "DISPATCH_STAGING_MEMBERS", "true")
				got := runBazel(t, report)
				requests := stub.requests()
				if got.code != tc.exit || len(requests) != tc.calls {
					t.Fatalf("after status %d, exit %d and %d requests, want exit %d after %d requests; stderr:\n%s",
						tc.status, got.code, len(requests), tc.exit, tc.calls, got.stderr)
				}
				for _, request := range requests {
					if request.path != "/api/v2/projects/ACME/"+row.route || !bytes.Equal(request.body, requests[0].body) {
						t.Fatalf("retry changed the route or report: %+v", request)
					}
				}
			})
		}
	}
	for _, tc := range []struct{ name, trailers, message string }{
		{"malformed", "Merge-bot-member: 30 " + want[0].Head, "invalid Merge-bot-member line"},
		{"repeated", fmt.Sprintf("Merge-bot-member: #30 %s\nMerge-bot-member: #30 %s", want[0].Head, want[1].Head), "distinct positive pull request number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git(t, repo, "commit", "-q", "--allow-empty", "-m", "invalid staging\n\n"+tc.trailers)
			bad := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			stub := newDispatchStub(t, storedAnswer)
			got := runBazel(t, bazelReport{results: []string{invocation}, unit: recordedUnit, commit: bad, project: "ACME",
				getenv: bazelEnv(stub.url, "GITHUB_EVENT_NAME", "push", "GITHUB_REF", ref, "DISPATCH_STAGING_MEMBERS", "true")})
			if got.code != 2 || len(stub.requests()) != 0 || !strings.Contains(got.stderr, tc.message) {
				t.Fatalf("invalid member lines: exit %d, requests %d, stderr %q", got.code, len(stub.requests()), got.stderr)
			}
		})
	}
}

// TestBazelSelectionRefusesIncompleteOrRepeatedSnapshots gives the reporter a selection file it
// cannot send whole: it exits 2 with no line and no request.
func TestBazelSelectionRefusesIncompleteOrRepeatedSnapshots(t *testing.T) {
	t.Parallel()
	fixture := readFixture(t, "testdata/configured-selection.json")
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
		{name: "not a complement", content: "[" + strings.Replace(first, `"reached": ["//example:checks_test"]`, `"reached": []`, 1) + "]", want: "complete complement"},
		{name: "null producer", content: withFirst(func(snapshot map[string]any) { snapshot["producer"] = nil }), want: "names no producer check run"},
		{name: "producer with no check run", content: withFirst(func(snapshot map[string]any) { delete(snapshot["producer"].(map[string]any), "check_run_id") }), want: "names no producer check run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "selection.json")
			if !row.missing {
				writeFile(t, path, row.content)
			}
			inputs, err := readSelectionFile(path, recordedCommit)
			if err == nil || !strings.Contains(err.Error(), row.want) || inputs != nil {
				t.Fatalf("invalid selection gave %+v, %v; want refusal containing %q", inputs, err, row.want)
			}
			stub := newDispatchStub(t, storedAnswer)
			got := runBazel(t, bazelReport{selection: path, commit: recordedCommit, project: "ACME", getenv: bazelEnv(stub.url)})
			if requests := stub.requests(); got.code != 2 || got.stdout != "" || len(requests) != 0 || !strings.Contains(got.stderr, row.want) {
				t.Fatalf("invalid selection: exit %d after %d requests, stdout %q, stderr %q", got.code, len(requests), got.stdout, got.stderr)
			}
		})
	}
}

// TestBazelReportHTTPOutcomes sends the recorded invocation's report to a stand-in of Dispatch
// that answers as each row says, and reads its one line: 201 with an id is reported; Dispatch's
// own router's 404 NO_ROUTE "no route for POST …", as main answered it before the report routes
// (the captured answer in testdata/router-not-found), alone or forwarded by the airlock proxy, is
// not_reported with a notice that names the method and path and no host, and exits 0; every other
// answer, /api/v1's 404 NOT_FOUND "no route for …" among them, and a request with no answer (a
// refused connection, a name that does not resolve), fails and exits 1. Each request carries the
// payload's bytes, the job's bearer and JSON's media type, and no line holds the token or any part
// of Dispatch's host or address.
func TestBazelReportHTTPOutcomes(t *testing.T) {
	t.Parallel()
	var capture struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	if err := json.Unmarshal(readFixture(t, "testdata/router-not-found/old-main-router-not-found.json"), &capture); err != nil {
		t.Fatal(err)
	}
	answering := func(status int, headers map[string]string, body string) func(http.ResponseWriter, *http.Request, int) {
		return func(w http.ResponseWriter, _ *http.Request, _ int) {
			for name, value := range headers {
				w.Header().Set(name, value)
			}
			w.WriteHeader(status)
			io.WriteString(w, body)
		}
	}
	jsonType := map[string]string{"Content-Type": "application/json"}
	forwarded := maps.Clone(capture.Headers)
	forwarded[proxyForwardedHeader] = "true"
	targets := "POST /api/v2/projects/ACME/ci-targets"
	for _, row := range []struct {
		name, prefix, route, why, id   string
		selection, refused, unresolved bool
		answer                         func(http.ResponseWriter, *http.Request, int)
		outcome                        string
		code                           int
	}{
		{name: "stored", answer: storedAnswer, outcome: "reported", id: "report-1"},
		{name: "the router's answer captured on old main", answer: answering(capture.Status, capture.Headers, capture.Body), outcome: "not_reported",
			why: "Dispatch does not serve POST /api/v2/projects/ACME/ci-targets yet (404 NO_ROUTE), so no report was written"},
		{name: "the router's answer the airlock proxy forwards", answer: answering(capture.Status, forwarded, capture.Body), outcome: "not_reported",
			why: "Dispatch does not serve POST /api/v2/projects/ACME/ci-targets yet (404 NO_ROUTE), so no report was written"},
		{name: "the router's answer of a selection", selection: true, answer: answering(capture.Status, jsonType, strings.Replace(capture.Body, "/ci-targets", "/ci-selections", 1)), outcome: "not_reported",
			why: "Dispatch does not serve POST /api/v2/projects/ACME/ci-selections yet (404 NO_ROUTE), so no report was written"},
		{name: "the router's answer under a base path", prefix: "/dispatch/", route: "POST /dispatch/api/v2/projects/ACME/ci-targets", answer: answering(capture.Status, jsonType, strings.Replace(capture.Body, "/api/v2", "/dispatch/api/v2", 1)), outcome: "not_reported",
			why: "Dispatch does not serve POST /dispatch/api/v2/projects/ACME/ci-targets yet (404 NO_ROUTE), so no report was written"},
		{name: "the router decodes an escaped base path", prefix: "/dis%20patch+base/", route: "POST /dis%20patch+base/api/v2/projects/ACME/ci-targets",
			answer: answering(capture.Status, jsonType, strings.Replace(capture.Body, "/api/v2", "/dis patch+base/api/v2", 1)), outcome: "not_reported",
			why: "Dispatch does not serve POST /dis%20patch+base/api/v2/projects/ACME/ci-targets yet (404 NO_ROUTE), so no report was written"},
		{name: "the router's NO_ROUTE names a different path", answer: answering(capture.Status, jsonType, strings.Replace(capture.Body, "/ci-targets", "/ci-selections", 1)), outcome: "failed", code: 1,
			why: "Dispatch answered 404 NO_ROUTE to " + targets + ": no route for POST /api/v2/projects/ACME/ci-selections"},
		{name: "the /api/v1 router's words with NOT_FOUND", answer: answering(404, jsonType, `{"code":"NOT_FOUND","error":"no route for POST /api/v2/projects/ACME/ci-targets"}`), outcome: "failed", code: 1,
			why: "Dispatch answered 404 NOT_FOUND to " + targets + ": no route for POST /api/v2/projects/ACME/ci-targets"},
		{name: "a project Dispatch does not know", answer: answering(404, jsonType, `{"code":"PROJECT_NOT_FOUND","error":"project ACME not found"}`), outcome: "failed", code: 1,
			why: "Dispatch answered 404 PROJECT_NOT_FOUND to " + targets + ": project ACME not found"},
		{name: "a resource Dispatch does not find", answer: answering(404, jsonType, `{"code":"NOT_FOUND","error":"not found"}`), outcome: "failed", code: 1,
			why: "Dispatch answered 404 NOT_FOUND to " + targets + ": not found"},
		{name: "a run event Dispatch refuses", answer: answering(403, jsonType, `{"code":"RUN_EVENT_REFUSED","error":"a run of event schedule reports no results"}`), outcome: "failed", code: 1,
			why: "Dispatch answered 403 RUN_EVENT_REFUSED to " + targets + ": a run of event schedule reports no results"},
		{name: "the airlock proxy's own router-shaped 404", answer: answering(404, map[string]string{"Content-Type": "application/json", proxyForwardedHeader: "false", proxyCodeHeader: "NOT_FOUND"}, capture.Body), outcome: "failed", code: 1,
			why: `the airlock proxy in front of Dispatch (Cipher-Proxy-Code "NOT_FOUND", Cipher-Proxy-Forwarded "false") answered 404 NO_ROUTE to ` + targets + ": no route for POST /api/v2/projects/ACME/ci-targets"},
		{name: "a 201 with no id", answer: answering(201, jsonType, `{}`), outcome: "failed", code: 1,
			why: "Dispatch answered 201 to " + targets + " with no report id: the outcome is unknown, and the report may have been stored"},
		{name: "a 200 with an id", answer: answering(200, jsonType, `{"id":"report-1"}`), outcome: "failed", code: 1,
			why: "Dispatch answered 200 to " + targets + " with no report id: the outcome is unknown, and the report may have been stored"},
		{name: "a 502 that is no JSON", answer: answering(502, nil, "bad gateway\n"), outcome: "failed", code: 1,
			why: "Dispatch answered 502 to " + targets + ": bad gateway"},
		{name: "a refusal that quotes the bearer", answer: answering(401, jsonType, `{"code":"AUTH_REQUIRED","error":"the bearer `+bazelToken+` is no GitHub token"}`), outcome: "failed", code: 1,
			why: "Dispatch answered 401 AUTH_REQUIRED to " + targets + ": the bearer " + redacted + " is no GitHub token"},
		{name: "a refused connection", refused: true, outcome: "failed", code: 1},
		{name: "a name that does not resolve", unresolved: true, outcome: "failed", code: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			report := bazelReport{results: []string{recordedInvocation}, unit: recordedUnit, commit: recordedCommit, project: "ACME"}
			check, test, payload := "Bazel report 1 of ordinary", recordedUnit, readFixture(t, recordedTargetsGolden)
			if row.selection {
				report = bazelReport{selection: "testdata/configured-selection.json", commit: recordedCommit, project: "ACME"}
				check, test, payload = `Bazel selection configuration ""`, "", readFixture(t, selectionGolden)
			}
			var stub *dispatchStub
			var hidden []string
			switch {
			case row.refused:
				address := testport.Refused(t)
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					t.Fatal(err)
				}
				hidden = []string{address, host, port}
				report.getenv = bazelEnv("http://" + address)
			case row.unresolved:
				// .invalid never resolves (RFC 2606); a client with no proxy dials it itself.
				label := fmt.Sprintf("dispatch-%016x", rand.Uint64())
				hidden = []string{label + ".invalid", label, ".invalid"}
				report.getenv = bazelEnv("http://" + label + ".invalid")
				report.client = &http.Client{Transport: &http.Transport{}}
			default:
				stub = newDispatchStub(t, row.answer)
				hidden = []string{strings.TrimPrefix(stub.url, "http://")}
				report.getenv = bazelEnv(stub.url + row.prefix)
			}
			got := runBazel(t, report)
			lines := parseLines(t, got.stdout)
			if len(lines) == 0 {
				t.Fatalf("no line; stderr:\n%s", got.stderr)
			}
			l := lines[0]
			switch {
			case row.refused:
				if l.Outcome != "failed" || l.ResultID != "" || l.Why != targets+" got no whole answer (dial: connect: connection refused): the outcome is unknown, and the report may have been stored" {
					t.Errorf("a refused connection gave %+v", l)
				}
			case row.unresolved:
				if l.Outcome != "failed" || l.ResultID != "" || !strings.HasPrefix(l.Why, targets+" got no whole answer (the DNS lookup of DISPATCH_URL's host failed: ") || !strings.HasSuffix(l.Why, "): the outcome is unknown, and the report may have been stored") {
					t.Errorf("a name that does not resolve gave %+v", l)
				}
			default:
				if want := (line{Check: check, Test: test, Outcome: row.outcome, ResultID: row.id, Why: row.why}); !equalLine(l, want) {
					t.Errorf("the line is %s, want %s", describe([]line{l}), describe([]line{want}))
				}
			}
			if got.code != row.code {
				t.Errorf("exit %d, want %d; stderr:\n%s", got.code, row.code, got.stderr)
			}
			if row.outcome == "not_reported" && !strings.Contains(got.stderr, "ci-report: notice: "+row.why+"\n") {
				t.Errorf("stderr gives no notice %q:\n%s", row.why, got.stderr)
			}
			if strings.Contains(got.stdout+got.stderr, bazelToken) {
				t.Errorf("a line holds the job's token:\n%s%s", got.stdout, got.stderr)
			}
			for _, part := range hidden {
				if strings.Contains(got.stdout+got.stderr, part) {
					t.Errorf("a line names %q, a part of Dispatch's host or address:\n%s%s", part, got.stdout, got.stderr)
				}
			}
			if stub == nil {
				return
			}
			route := row.route
			if route == "" {
				route = targets
				if row.selection {
					route = "POST /api/v2/projects/ACME/ci-selections"
				}
			}
			requests := stub.requests()
			if len(requests) == 0 {
				t.Fatal("the stub got no request")
			}
			request := requests[0]
			firstPayload, _, _ := bytes.Cut(payload, []byte("\n"))
			if request.method+" "+request.path != route || request.authorization != "Bearer "+bazelToken || request.contentType != "application/json" || request.accept != "application/json" || !bytes.Equal(request.body, firstPayload) {
				t.Errorf("the request is %s %s with Authorization %q, Content-Type %q, Accept %q and a body equal to the payload %t; want %s with the job's bearer and JSON",
					request.method, request.path, request.authorization, request.contentType, request.accept, bytes.Equal(request.body, firstPayload), route)
			}
		})
	}
}

// TestABazelReportRenewsATokenNearItsExp holds a job token whose exp is 30 s away, less than a
// call's bound and the margin: before the request the reporter asks GitHub's token endpoint for a
// new token of DISPATCH_RESULTS_AUDIENCE, masks it, and the request presents it; no JSON line holds
// either token.
func TestABazelReportRenewsATokenNearItsExp(t *testing.T) {
	t.Parallel()
	endpoint := newTokenEndpoint(t, http.StatusOK, time.Now)
	held := jwtUntil(time.Now().Add(30 * time.Second))
	stub := newDispatchStub(t, storedAnswer)
	getenv := bazelEnv(stub.url, resultsToken, held, oidcRequest[0], endpoint.url, oidcRequest[1], requestBearer, resultsAudience, writeAudience)
	got := runBazel(t, bazelReport{results: []string{recordedInvocation}, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: getenv})
	audiences, minted := endpoint.asked()
	requests := stub.requests()
	if got.code != 0 || len(requests) != 1 || len(minted) != 1 || !slices.Equal(audiences, []string{writeAudience}) {
		t.Fatalf("exit %d after %d requests and %d new tokens of %v; stderr:\n%s", got.code, len(requests), len(minted), audiences, got.stderr)
	}
	for token := range minted {
		if requests[0].authorization != "Bearer "+token || !strings.Contains(got.stderr, "::add-mask::"+token+"\n") {
			t.Errorf("the request presented %q, and stderr masks the new token %t", requests[0].authorization, strings.Contains(got.stderr, "::add-mask::"+token))
		}
		if strings.Contains(got.stdout, token) || strings.Contains(got.stdout, held) {
			t.Errorf("a JSON line holds a token:\n%s", got.stdout)
		}
	}
}

// TestTheReportersTotalDeadlineNamesEachReportItDidNotFinish sends the three snapshots of the
// configured selection: a deadline already passed sends none, and each line names the deadline
// and that nothing of it was written; a request still out at the deadline (the stub holds it) is
// ended then, well before reportBound, its line naming the deadline and an unknown outcome, and
// the two later snapshots are not sent; a deadline that does not come changes nothing; and a
// deadline that is no RFC 3339 time sends nothing. Each unfinished report exits 1.
func TestTheReportersTotalDeadlineNamesEachReportItDidNotFinish(t *testing.T) {
	t.Parallel()
	const selection = "testdata/configured-selection.json"
	checks := []string{`Bazel selection configuration ""`, `Bazel selection configuration "race"`, `Bazel selection configuration "natslive race"`}
	held := func(w http.ResponseWriter, r *http.Request, _ int) { <-r.Context().Done() }
	send := func(t *testing.T, answer func(http.ResponseWriter, *http.Request, int), deadline time.Time) (result, *dispatchStub, time.Duration) {
		t.Helper()
		stub := newDispatchStub(t, answer)
		started := time.Now()
		got := runBazel(t, bazelReport{selection: selection, commit: recordedCommit, project: "ACME", deadline: deadline, getenv: bazelEnv(stub.url)})
		return got, stub, time.Since(started)
	}
	notSent := func(deadline string) string {
		return "not sent: the reporter's total deadline, " + deadline + " (--deadline), passed before this report's request, so nothing of it was written"
	}
	t.Run("a deadline already passed sends nothing and names each report", func(t *testing.T) {
		t.Parallel()
		deadline := time.Now().Add(-time.Second).Truncate(time.Second)
		got, stub, _ := send(t, storedAnswer, deadline)
		var want []line
		for _, check := range checks {
			want = append(want, line{Check: check, Outcome: "failed", Why: notSent(deadline.UTC().Format(time.RFC3339))})
		}
		expectLines(t, got.stdout, want)
		if requests := stub.requests(); got.code != 1 || len(requests) != 0 || !strings.Contains(got.stderr, "passed: 3 Bazel reports were not sent") {
			t.Errorf("exit %d after %d requests, stderr %q; want exit 1, no request and the deadline named", got.code, len(requests), got.stderr)
		}
	})
	t.Run("a request still out at the deadline is ended, and the later reports are not sent", func(t *testing.T) {
		t.Parallel()
		// Whole seconds, as RFC 3339 writes them; 3 s is many times what a loopback request takes.
		deadline := time.Now().Add(3 * time.Second).Truncate(time.Second)
		got, stub, took := send(t, held, deadline)
		at := deadline.UTC().Format(time.RFC3339)
		expectLines(t, got.stdout, []line{
			{Check: checks[0], Outcome: "failed", Why: "the reporter's total deadline, " + at + " (--deadline), passed while POST /api/v2/projects/ACME/ci-selections was out, so the reporter ended it: the outcome is unknown, and the report may have been stored"},
			{Check: checks[1], Outcome: "failed", Why: notSent(at)},
			{Check: checks[2], Outcome: "failed", Why: notSent(at)},
		})
		if requests := stub.requests(); got.code != 1 || len(requests) != 1 || took >= reportBound/2 {
			t.Errorf("exit %d after %d requests in %s; want exit 1 after one request, ended by the deadline and not by reportBound (%s)", got.code, len(requests), took, reportBound)
		}
	})
	t.Run("a deadline that does not come keeps every request", func(t *testing.T) {
		t.Parallel()
		got, stub, _ := send(t, storedAnswer, time.Now().Add(time.Hour))
		lines := parseLines(t, got.stdout)
		if requests := stub.requests(); got.code != 0 || len(requests) != 3 || len(lines) != 3 {
			t.Fatalf("exit %d after %d requests, %d lines: %s", got.code, len(requests), len(lines), got.stderr)
		}
		for index, l := range lines {
			if l.Check != checks[index] || l.Outcome != "reported" || l.ResultID == "" {
				t.Errorf("snapshot %d was not stored: %+v", index, l)
			}
		}
	})
	t.Run("a deadline that is no RFC 3339 time sends nothing", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := run([]string{"--bazel-selection", selection, "--commit", recordedCommit, "--project", "ACME", "--deadline", "tomorrow"}, &stdout, &stderr)
		if want := "ci-report: --deadline is an RFC 3339 time, such as 2026-12-10T15:04:05Z, not \"tomorrow\"\n" + usage + "\n"; code != 2 || stdout.Len() != 0 || stderr.String() != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2 and stderr %q", code, &stdout, &stderr, want)
		}
	})
}

// TestTheBazelModesArguments gives the Bazel modes arguments they do not take, each refused with
// exit 2, one line and the usage before any request, and an environment they cannot send with;
// and runs the built reporter with the flags in the order the action gives them, over two
// invocations, against the stand-in of Dispatch named in its environment.
func TestTheBazelModesArguments(t *testing.T) {
	t.Parallel()
	const selection = "testdata/configured-selection.json"
	results := []string{"--bazel-results", recordedInvocation, "--unit", recordedUnit, "--commit", recordedCommit, "--project", "ACME"}
	for _, row := range []struct {
		args []string
		line string
	}{
		{append(slices.Clone(results), "--bazel-selection", selection), "takes --bazel-results or --bazel-selection, and not both"},
		{append(slices.Clone(results), "--dispatch-cli", "dispatch"), "--dispatch-cli does not go with --bazel-results"},
		{append(slices.Clone(results), "--report", "report.jsonl"), "--report does not go with --bazel-results"},
		{[]string{"--bazel-selection", selection, "--unit", recordedUnit, "--commit", recordedCommit, "--project", "ACME"}, "--unit does not go with --bazel-selection"},
		{[]string{"--bazel-selection", selection, "--dir", ".dispatch/spec", "--commit", recordedCommit, "--project", "ACME"}, "--dir does not go with --bazel-selection"},
		{results[:2], "--unit is required"},
		{results[:4], "--commit is required"},
		{results[:6], "--project is required"},
		{[]string{"--bazel-selection", selection, "--project", "ACME"}, "--commit is required"},
		{slices.Concat([]string{"--bazel-results", ""}, results[2:]), "--bazel-results is required"},
		{slices.Concat([]string{"--bazel-results", "", "--bazel-results", recordedInvocation}, results[2:]), "--bazel-results names no directory"},
		{slices.Concat(results, []string{"--bazel-results", "elsewhere/ordinary"}), `--bazel-results gives two directories of the invocation "ordinary", ` + recordedInvocation + " and elsewhere/ordinary"},
		{slices.Concat(results[:4], []string{"--commit", "HEAD", "--project", "ACME"}), `--commit is a full commit id (40 lowercase hex characters, or 64 for a SHA-256 repository), not "HEAD"`},
		{[]string{"--dir", ".dispatch/spec", "--job", job, "--report", "report.jsonl", "--project", "ACME", "--unit", recordedUnit}, "--unit goes only with --bazel-results or --bazel-selection"},
		{[]string{"--dir", ".dispatch/spec", "--job", job, "--report", "report.jsonl", "--project", "ACME", "--deadline", "2026-12-10T15:04:05Z"}, "--deadline goes only with --bazel-results or --bazel-selection"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(row.args, &stdout, &stderr)
		if want := "ci-report: " + row.line + "\n" + usage + "\n"; code != 2 || stdout.Len() != 0 || stderr.String() != want {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 2 and stderr %q", row.args, code, &stdout, &stderr, want)
		}
	}
	for _, row := range []struct {
		name   string
		getenv func(string) string
		line   string
	}{
		{"no DISPATCH_URL", bazelEnv(""), "DISPATCH_URL is empty or not set, so no report can be sent"},
		{"a DISPATCH_URL of another scheme", bazelEnv("ftp://dispatch.example.test"), "DISPATCH_URL is no http or https URL with a host and no user, query or fragment, so no report can be sent"},
		{"a DISPATCH_URL with a user", bazelEnv("https://user:secret@dispatch.example.test"), "DISPATCH_URL is no http or https URL with a host and no user, query or fragment, so no report can be sent"},
		{"no token", bazelEnv("https://dispatch.example.test", resultsToken, ""), "DISPATCH_RESULTS_TOKEN is empty or not set, so no report can be sent"},
	} {
		got := runBazel(t, bazelReport{results: []string{recordedInvocation}, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: row.getenv})
		if want := "ci-report: " + row.line + "\n"; got.code != 2 || got.stdout != "" || got.stderr != want {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 2 and stderr %q", row.name, got.code, got.stdout, got.stderr, want)
		}
	}

	binary := cmdtest.Build(t, "ci-report")
	stub := newDispatchStub(t, storedAnswer)
	fresh := invocationCopy(t, "fresh")
	fixture, err := filepath.Abs(recordedInvocation)
	if err != nil {
		t.Fatal(err)
	}
	got := runReporter(t, binary, t.TempDir(), []string{envVar(dispatchURL, stub.url), envVar(resultsToken, bazelToken)},
		"--bazel-results", fixture, "--bazel-results", fresh, "--unit", recordedUnit, "--commit", recordedCommit, "--project", "ACME", "--deadline", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	expectLines(t, got.stdout, []line{
		{Check: "Bazel report 1 of ordinary", Test: recordedUnit, Outcome: "reported", ResultID: "report-1"},
		{Check: "Bazel report 1 of fresh", Test: recordedUnit, Outcome: "reported", ResultID: "report-2"},
	})
	requests := stub.requests()
	if got.code != 0 || len(requests) != 2 {
		t.Fatalf("the built reporter exited %d after %d requests; stderr:\n%s", got.code, len(requests), got.stderr)
	}
	golden := readFixture(t, recordedTargetsGolden)
	if !bytes.Equal(requests[0].body, bytes.TrimSuffix(golden, []byte("\n"))) || requests[0].authorization != "Bearer "+bazelToken {
		t.Errorf("the built reporter sent another first body or bearer %q:\n%s", requests[0].authorization, requests[0].body)
	}
	if !bytes.Equal(requests[1].body, bytes.Replace(requests[0].body, []byte(`"invocation":"ordinary"`), []byte(`"invocation":"fresh"`), 1)) {
		t.Errorf("the second invocation's body is not the first's under its own invocation:\n%s", requests[1].body)
	}
}

func TestBazelInvocationUnits(t *testing.T) {
	t.Parallel()
	const jobUnit = "test-arm64"
	const canaryUnit = "test-arm64 (12)"
	const freshUnit = "test-arm64 (13)"
	ordinary, err := filepath.Abs(recordedInvocation)
	if err != nil {
		t.Fatal(err)
	}
	canary := invocationCopy(t, "docker-canary")
	fresh := invocationCopy(t, "fresh")
	binary := cmdtest.Build(t, "ci-report")
	baseArgs := []string{"--bazel-results", ordinary, "--bazel-results", canary, "--unit", jobUnit, "--commit", recordedCommit, "--project", "ACME"}
	t.Run("units are set per invocation", func(t *testing.T) {
		stub := newDispatchStub(t, storedAnswer)
		args := slices.Concat(baseArgs, []string{"--bazel-results", fresh,
			"--bazel-results-unit", canary + "=" + canaryUnit, "--bazel-results-unit", fresh + "=" + freshUnit})
		got := runReporter(t, binary, t.TempDir(), []string{envVar(dispatchURL, stub.url), envVar(resultsToken, bazelToken)}, args...)
		requests := stub.requests()
		if got.code != 0 || len(requests) != 3 {
			t.Fatalf("exit %d after %d posts, want exit 0 after three posts:\n%s%s", got.code, len(requests), got.stdout, got.stderr)
		}
		expectLines(t, got.stdout, []line{
			{Check: "Bazel report 1 of ordinary", Test: jobUnit, Outcome: "reported", ResultID: "report-1"},
			{Check: "Bazel report 1 of docker-canary", Test: canaryUnit, Outcome: "reported", ResultID: "report-2"},
			{Check: "Bazel report 1 of fresh", Test: freshUnit, Outcome: "reported", ResultID: "report-3"},
		})
		for i, want := range []struct{ dir, unit string }{{"ordinary", jobUnit}, {"docker-canary", canaryUnit}, {"fresh", freshUnit}} {
			var posted citarget.TargetReportInput
			if err := json.Unmarshal(requests[i].body, &posted); err != nil {
				t.Fatal(err)
			}
			if posted.Invocation != want.dir || posted.Unit != want.unit || len(posted.Records) == 0 {
				t.Errorf("post %d: got invocation %q, unit %q and %d records; want %q, %q and records",
					i+1, posted.Invocation, posted.Unit, len(posted.Records), want.dir, want.unit)
			}
		}
	})
	for _, row := range []struct {
		name, why string
		args      []string
	}{
		{"missing separator", "--bazel-results-unit requires <dir>=<unit>", []string{"--bazel-results-unit", canary}},
		{"empty unit", "--bazel-results-unit requires <dir>=<unit>", []string{"--bazel-results-unit", canary + "="}},
		{"unknown directory", "was not given to --bazel-results", []string{"--bazel-results-unit", fresh + "=" + canaryUnit}},
		{"duplicate directory", "--bazel-results-unit repeats the directory", []string{"--bazel-results-unit", canary + "=" + canaryUnit, "--bazel-results-unit", canary + "=" + freshUnit}},
	} {
		t.Run(row.name, func(t *testing.T) {
			stub := newDispatchStub(t, storedAnswer)
			got := runReporter(t, binary, t.TempDir(), []string{envVar(dispatchURL, stub.url), envVar(resultsToken, bazelToken)}, slices.Concat(baseArgs, row.args)...)
			if n := len(stub.requests()); got.code != 2 || n != 0 || got.stdout != "" || !strings.Contains(got.stderr, row.why) {
				t.Fatalf("want exit 2 and no posts, with %q on stderr; got exit %d after %d posts:\n%s%s", row.why, got.code, n, got.stdout, got.stderr)
			}
		})
	}
}

// The execution kind of each reported result is BEP's alone. The shared capture copies a kind
// into test-results.jsonl, and the reporter never reads that copy: a copy that says a reused
// result executed, or the reverse, or says nothing, changes no reported kind, while a status that
// disagrees with BEP still refuses the capture. The recorded invocation keeps its BEP kinds when
// a copy of its records says otherwise.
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
		bep.WriteString(lastMessageEvent)
		writeFile(t, filepath.Join(directory, "bep.json"), bep.String())
		writeFile(t, filepath.Join(directory, "test-results.jsonl"), records.String())
		return directory
	}
	t.Run("each kind is its build event's, whatever the copy says", func(t *testing.T) {
		loaded, err := readBazelResults(capture(t, ""), "checks", otherSHA, nil)
		batches := loaded.batches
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
		if loaded, err := readBazelResults(capture(t, rows[1].label), "checks", otherSHA, nil); err == nil || !strings.Contains(err.Error(), "disagrees with Bazel for "+rows[1].label) || loaded.batches != nil {
			t.Fatalf("a copied status unlike BEP's gave %+v, %v", loaded, err)
		}
	})
	t.Run("the recorded invocation keeps its build events' kinds", func(t *testing.T) {
		directory := invocationCopy(t, "ordinary")
		var rewritten bytes.Buffer
		for record := range strings.Lines(string(readFixture(t, filepath.Join(recordedInvocation, "test-results.jsonl")))) {
			var members map[string]json.RawMessage
			if err := json.Unmarshal([]byte(record), &members); err != nil {
				t.Fatal(err)
			}
			members["execution"] = json.RawMessage(`"reused-remote"`)
			if string(members["status"]) == "null" {
				members["execution"] = json.RawMessage(`"reused-local"`)
			}
			if err := json.NewEncoder(&rewritten).Encode(members); err != nil {
				t.Fatal(err)
			}
		}
		replaceEntry(t, directory, "test-results.jsonl", rewritten.String())
		loaded, err := readBazelResults(directory, recordedUnit, recordedCommit, nil)
		batches := loaded.batches
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(batches[0])
		if err != nil {
			t.Fatal(err)
		}
		golden := readFixture(t, recordedTargetsGolden)
		if !bytes.Equal(append(payload, '\n'), golden) {
			t.Errorf("a copy of the records whose kinds all say reused-remote changed the report:\n%s", payload)
		}
	})
}

func TestTargetBatchesKeepAtomicTargetsAndBounds(t *testing.T) {
	t.Parallel()
	record := func(label string, size int) citarget.Record {
		return citarget.Record{ID: citarget.ResultID{Label: label}, Cases: []citarget.Case{{Name: strings.Repeat("x", size), Status: "pass"}}}
	}
	input := citarget.TargetReportInput{Commit: otherSHA, Unit: "checks", Invocation: "one",
		Records:   []citarget.Record{record("//example:b", contracts.JSONRequestMaxBytes/2), record("//example:a", contracts.JSONRequestMaxBytes/2)},
		Summaries: []citarget.Summary{{Label: "//example:b"}, {Label: "//example:a"}}}
	batches, withheld, err := targetBatches(input)
	if err != nil || len(withheld) != 0 || len(batches) != 2 {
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
	oversized := input
	oversized.Records = []citarget.Record{record("//example:a", 0), record("//example:b", contracts.JSONRequestMaxBytes), record("//example:c", 0)}
	oversized.Summaries = []citarget.Summary{{Label: "//example:a"}, {Label: "//example:b"}, {Label: "//example:c"}}
	for range citarget.MaxRecords + 1 {
		oversized.Records = append(oversized.Records, record("//example:d", 0))
	}
	batches, withheld, err = targetBatches(oversized)
	if err != nil || len(batches) != 1 || len(withheld) != 2 {
		t.Fatalf("oversized targets gave %d batches and %v, %v; want one batch and two withheld targets", len(batches), withheld, err)
	}
	for i, label := range []string{"//example:b", "//example:d"} {
		failure := withheld[i]
		if failure.label != label || !strings.Contains(failure.err.Error(), "atomic batch bound") {
			t.Errorf("want a bound refusal for %s, got %+v", label, failure)
		}
	}
	batch := batches[0]
	if len(batch.Records) != 2 || len(batch.Summaries) != 2 || batch.Records[0].ID.Label != "//example:a" ||
		batch.Records[1].ID.Label != "//example:c" || batch.Summaries[0].Label != "//example:a" || batch.Summaries[1].Label != "//example:c" {
		t.Fatalf("oversized labels affected the other targets: %+v", batch)
	}
}

func TestBazelModesSendSHA256Commits(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	head, tested, base := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	t.Run("target commit", func(t *testing.T) {
		stub := newDispatchStub(t, storedAnswer)
		dir, err := filepath.Abs(recordedInvocation)
		if err != nil {
			t.Fatal(err)
		}
		got := runReporter(t, binary, t.TempDir(), []string{envVar(dispatchURL, stub.url), envVar(resultsToken, bazelToken)},
			"--bazel-results", dir, "--unit", recordedUnit, "--commit", head, "--project", "ACME")
		requests := stub.requests()
		if got.code != 0 || len(requests) == 0 {
			t.Fatalf("target report: exit %d after %d requests; stderr:\n%s", got.code, len(requests), got.stderr)
		}
		for _, req := range requests {
			var sent citarget.TargetReportInput
			if err := json.Unmarshal(req.body, &sent); err != nil {
				t.Fatal(err)
			}
			if req.path != "/api/v2/projects/ACME/ci-targets" || sent.Commit != head {
				t.Errorf("target report went to %s at %q, want ci-targets at %q", req.path, sent.Commit, head)
			}
		}
	})
	t.Run("selection commit and selector inputs", func(t *testing.T) {
		stub := newDispatchStub(t, storedAnswer)
		var snapshots []citarget.SelectionReportInput
		if err := json.Unmarshal(readFixture(t, "testdata/configured-selection.json"), &snapshots); err != nil || len(snapshots) == 0 {
			t.Fatalf("load selection fixture: %d snapshots, %v", len(snapshots), err)
		}
		input := snapshots[0]
		input.Commit, input.TestedTree, input.Base = "", tested, base
		data, err := json.Marshal([]citarget.SelectionReportInput{input})
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "selection.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got := runReporter(t, binary, dir, []string{envVar(dispatchURL, stub.url), envVar(resultsToken, bazelToken)},
			"--bazel-selection", path, "--commit", head, "--project", "ACME")
		requests := stub.requests()
		if got.code != 0 || len(requests) != 1 {
			t.Fatalf("selection report: exit %d after %d requests; stderr:\n%s", got.code, len(requests), got.stderr)
		}
		var sent citarget.SelectionReportInput
		if err := json.Unmarshal(requests[0].body, &sent); err != nil {
			t.Fatal(err)
		}
		if requests[0].path != "/api/v2/projects/ACME/ci-selections" || sent.Commit != head || sent.TestedTree != tested || sent.Base != base {
			t.Errorf("selection report request to %s: %s", requests[0].path, requests[0].body)
		}
	})
}

// The reporter's unit must distinguish canary legs, but stay the same when a leg reruns.
func TestStagingCanaryFailureSurvivesARerunOfAnotherLeg(t *testing.T) {
	const target = "//packages/envoy/internal/dockercanary:dockercanary_test"
	makeCapture := func(status string) string {
		dir := filepath.Join(t.TempDir(), "docker-canary")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf(`{"label":%q,"configuration":{"id":"cfg"},"run":1,"shard":1,"attempt":1}`, target)
		writeFile(t, filepath.Join(dir, "configs.json"), `["ci"]`)
		writeFile(t, filepath.Join(dir, "test-results.jsonl"), fmt.Sprintf(`{"id":%s,"status":%q}`+"\n", id, status))
		writeFile(t, filepath.Join(dir, "bep.json"), fmt.Sprintf(
			`{"id":{"targetConfigured":{"label":%q}},"configured":{"targetKind":"sh_test rule"}}`+"\n"+
				`{"id":{"testResult":%s},"testResult":{"status":%q}}`+"\n"+
				`{"id":{"testSummary":{"label":%q,"configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":%q,"totalRunCount":1}}`+"\n",
			target, id, status, target, status)+lastMessageEvent)
		return dir
	}
	failing, passing := makeCapture("FAILED"), makeCapture("PASSED")
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "staging\n\nMerge-bot-member: #12 "+recordedCommit)
	commit := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	binary := cmdtest.Build(t, "ci-report")
	stub := newDispatchStub(t, storedAnswer)
	env := []string{envVar(dispatchURL, stub.url), envVar(resultsToken, bazelToken),
		envVar("GITHUB_EVENT_NAME", "push"), envVar("GITHUB_REF", "refs/heads/automation/merge-bot/example/1"),
		envVar("DISPATCH_STAGING_MEMBERS", "true")}
	var evidence citarget.Evidence
	for i, row := range []struct {
		capture, leg, want string
		attempt            int64
	}{
		{failing, "test-arm64 (1)", citarget.StateFail, 1},
		{passing, "test-arm64 (2)", citarget.StateFail, 1},
		{passing, "test-arm64 (2)", citarget.StateFail, 2},
		{passing, "test-arm64 (1)", citarget.StatePass, 3},
	} {
		got := runReporter(t, binary, repo, env, "--bazel-results", row.capture,
			"--bazel-results-unit", row.capture+"="+row.leg, "--unit", "test-arm64",
			"--commit", commit, "--project", "ACME")
		requests := stub.requests()
		if got.code != 0 || len(requests) != i+1 {
			t.Fatalf("%s attempt %d: exit %d and %d requests, want exit 0 and %d requests:\n%s",
				row.leg, row.attempt, got.code, len(requests), i+1, got.stderr)
		}
		var posted citarget.TargetReportInput
		if err := json.Unmarshal(requests[i].body, &posted); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(posted.Members, []citarget.GroupMember{{Number: 12, Head: recordedCommit}}) {
			t.Errorf("report for %s attempt %d lost staging members: %+v", row.leg, row.attempt, posted.Members)
		}
		evidence.Reports = append(evidence.Reports, citarget.Report{Header: citarget.Header{
			Commit: posted.Commit, Job: "test-arm64", Unit: posted.Unit, Configuration: posted.Configuration,
			Invocation: posted.Invocation, RunID: 100, RunAttempt: row.attempt, CheckRunID: int64(200 + i),
		}, Records: posted.Records, Summaries: posted.Summaries})
		if answer := citarget.DeriveAt(evidence, commit, citarget.Selector{Target: target}); answer.State != row.want {
			t.Errorf("%s attempt %d reported unit %q: canary verdict = %s, want %s",
				row.leg, row.attempt, posted.Unit, answer.State, row.want)
		}
	}
}
