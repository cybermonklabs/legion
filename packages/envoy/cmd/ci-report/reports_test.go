package main

//ci:reads packages/envoy/internal/dispatch/specgraph/testdata/gotest/ownlines.jsonl printedLines joins ../../internal/dispatch/specgraph/testdata/gotest, whose ownlines.jsonl TestAVerdictIsTheTestsOwnEndEvent gives the reporter as a --report
//ci:reads packages/envoy/internal/dispatch/specgraph/testdata/gotest/plainlines.jsonl printedLines joins ../../internal/dispatch/specgraph/testdata/gotest, whose plainlines.jsonl TestAVerdictIsTheTestsOwnEndEvent gives the reporter as a --report

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// The reporter takes the job's go test -json files, one --report each: it reads each on its own
// and joins their outcomes, so the probe's report cut in two files, the package claims in one and
// every other event in the other, writes what the whole report writes, and the probe's report in
// two files, named as two targets' files of one leg, holds two runs of each test, which gets no
// result, and whose line fails the run naming both files. A models property that two files hold
// fails the run the same way, though its report's package is models:<model id> and its check's
// selector is <model id> <property>.
func TestEachReportIsReadOnItsOwnAndJoined(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)

	t.Run("the report cut in two files writes each result the whole report writes", func(t *testing.T) {
		t.Parallel()
		whole, err := os.ReadFile(p.report)
		if err != nil {
			t.Fatal(err)
		}
		var claims, rest strings.Builder
		for event := range strings.Lines(string(whole)) {
			var e struct{ Package string }
			if err := json.Unmarshal([]byte(event), &e); err != nil {
				t.Fatalf("the probe's report holds a line that is no event: %q (%v)", event, err)
			}
			if e.Package == "example.com/acme/probe/claims" {
				claims.WriteString(event)
			} else {
				rest.WriteString(event)
			}
		}
		if claims.Len() == 0 || rest.Len() == 0 {
			t.Fatalf("the probe's report does not cut in two: the package claims holds %d bytes of it, the rest %d", claims.Len(), rest.Len())
		}
		files := t.TempDir()
		first, second := filepath.Join(files, "claims.jsonl"), filepath.Join(files, "rest.jsonl")
		writeFile(t, first, claims.String())
		writeFile(t, second, rest.String())
		dir, commit := checkout(t, probeSpec)
		stub := newStub(t)
		args := p.args(stub.path)
		at := slices.Index(args, p.report)
		args = slices.Concat(args[:at], []string{first, "--report", second}, args[at+1:])
		got := runReporter(t, binary, dir, stub.env("store"), args...)
		if got.code != 0 {
			t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
		}
		expectLines(t, got.stdout, p.stored())
		expectCalls(t, stub, p.wantCalls(t, commit))
	})

	t.Run("a test two targets' reports hold writes no result, and its line fails the run naming both reports", func(t *testing.T) {
		t.Parallel()
		report, err := os.ReadFile(p.report)
		if err != nil {
			t.Fatal(err)
		}
		a := filepath.Join(t.TempDir(), "bazel-legs-1-example.com-acme-probe-claims-claims_test-1-0-1.jsonl")
		b := filepath.Join(t.TempDir(), "forced-order-probe.claims.claims_order_test-AbCdEf.jsonl")
		writeFile(t, a, string(report))
		writeFile(t, b, string(report))
		dir, _ := checkout(t, probeSpec)
		stub := newStub(t)
		args := p.args(stub.path)
		at := slices.Index(args, p.report)
		args = slices.Concat(args[:at], []string{a, "--report", b}, args[at+1:])
		got := runReporter(t, binary, dir, stub.env("store"), args...)
		if got.code != 1 {
			t.Fatalf("exit %d, want 1; stderr:\n%s", got.code, got.stderr)
		}
		want := p.lines(nil, nil, nil, nil)
		runs := []string{
			"a-read-of-many-claims-ends-in-time",
			"the-claim-has-one-name",
			"the-claim-stays-after-a-restart",
			"the-daemon-waits-for-the-database",
			"the-owner-stays-after-a-restart",
		}
		for i := range want {
			if slices.Contains(runs, want[i].Check) {
				want[i].Outcome, want[i].Exit, want[i].Stored = "two_tests", new(-1), new(false)
				want[i].Why = fmt.Sprintf("the test %s ran in 2 reports of this job's leg, %s, %s; Dispatch keys a result by job and leg and not by the target, run, shard or attempt a file holds, so no result is written", want[i].Test, filepath.Base(a), filepath.Base(b))
			}
		}
		expectLines(t, got.stdout, want)
		expectCalls(t, stub, nil)
		if summary := "; 0 results written, 0 calls failed; 5 tests ran in two reports\n"; !strings.HasSuffix(got.stderr, summary) {
			t.Errorf("stderr does not end with %q:\n%s", summary, got.stderr)
		}
	})

	t.Run("a models property two reports hold writes no result, and its line fails the run naming both reports", func(t *testing.T) {
		t.Parallel()
		spec := t.TempDir()
		writeFile(t, filepath.Join(spec, "model.yaml"), modelSpec)
		dir, _ := checkout(t, spec)
		a := filepath.Join(t.TempDir(), "models-fixture-a.jsonl")
		b := filepath.Join(t.TempDir(), "models-fixture-b.jsonl")
		writeFile(t, a, modelReport)
		writeFile(t, b, modelReport)
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"),
			"--dir", ".dispatch/spec", "--job", job, "--report", a, "--report", b, "--project", "ACME", "--dispatch-cli", stub.path)
		if got.code != 1 {
			t.Fatalf("exit %d, want 1; stdout:\n%s\nstderr:\n%s", got.code, got.stdout, got.stderr)
		}
		test := "fixture mutex"
		expectLines(t, got.stdout, []line{{
			Check: "the-model-keeps-one-holder", Test: test, Outcome: "two_tests", Exit: new(-1), Stored: new(false),
			Why: fmt.Sprintf("the test %s ran in 2 reports of this job's leg, %s, %s; Dispatch keys a result by job and leg and not by the target, run, shard or attempt a file holds, so no result is written", test, filepath.Base(a), filepath.Base(b)),
		}})
		expectCalls(t, stub, nil)
		if summary := "; 0 results written, 0 calls failed; 1 tests ran in two reports\n"; !strings.HasSuffix(got.stderr, summary) {
			t.Errorf("stderr does not end with %q:\n%s", summary, got.stderr)
		}
	})
}

// modelSpec is a spec file of one check of go-checks whose runner is models: the property mutex of
// the model fixture.
const modelSpec = `---
type: requirement
id: the-model-holds
kind: behavior
text:
  - The model holds its property on each commit.
---
type: check
id: the-model-keeps-one-holder
serves: the-model-holds
subject: code
procedure: program
test:
  runner: models
  selector: fixture mutex
  job: go-checks
claim: The model lets one holder in at a time.
procedure_text:
  - The program runs the model one time.
  - It must find no violation.
failing_example:
  - A model that lets two holders in.
`

// modelReport is one run of the property mutex of the model fixture, as the models command writes
// its report (internal/dispatch/specgraph's testdata/models/report.jsonl): go test -json events of
// the package models:fixture.
const modelReport = `{"Package":"models:fixture","Action":"start"}
{"Package":"models:fixture","Action":"run","Test":"mutex"}
{"Package":"models:fixture","Action":"output","Test":"mutex","OutputType":"frame","Output":"=== RUN   mutex\n"}
{"Package":"models:fixture","Action":"output","Test":"mutex","Output":"PASS fixture mutex simulate: no violation of mutex found\n"}
{"Package":"models:fixture","Action":"output","Test":"mutex","OutputType":"frame","Output":"--- PASS: mutex (5.53s)\n"}
{"Package":"models:fixture","Action":"pass","Test":"mutex","Elapsed":5.53}
{"Package":"models:fixture","Action":"output","Output":"ok  \tmodels:fixture\t5.6s\n"}
{"Package":"models:fixture","Action":"pass","Elapsed":5.6}
`

// printedLines is internal/dispatch/specgraph's go test reports of the packages of its
// testdata/gotest/cases, each a real run of go test -json with no -v, which its make-reports.sh
// makes again.
var printedLines = filepath.Join("..", "..", "internal", "dispatch", "specgraph", "testdata", "gotest")

// printedLinesSpec is a spec file of three checks of go-checks over the tests of printedLines'
// ownlines.jsonl and plainlines.jsonl.
const printedLinesSpec = `---
type: requirement
id: a-verdict-is-the-end-of-the-test
kind: behavior
text:
  - Each result holds the verdict of the end of its own test, whatever a test prints.
---
type: check
id: prints-its-own-pass-line-then-fails
serves: a-verdict-is-the-end-of-the-test
subject: code
procedure: program
test:
  runner: go
  selector: example.com/acme/gotest/ownlines TestPrintsAPassLineOfItselfThenFails
  job: go-checks
claim: The test that prints the pass line of its own name and then fails passes.
procedure_text:
  - The program runs the test one time.
  - It must find no failure.
failing_example:
  - A test that fails.
---
type: check
id: fails-under-a-printed-pass-line
serves: a-verdict-is-the-end-of-the-test
subject: code
procedure: program
test:
  runner: go
  selector: example.com/acme/gotest/plainlines TestFails
  job: go-checks
claim: The test that fails before another test prints its pass line passes.
procedure_text:
  - The program runs the test one time.
  - It must find no failure.
failing_example:
  - A test that fails.
---
type: check
id: never-ran-under-a-printed-pass-line
serves: a-verdict-is-the-end-of-the-test
subject: code
procedure: program
test:
  runner: go
  selector: example.com/acme/gotest/plainlines TestGhost
  job: go-checks
claim: The test that never ran and whose pass line another test prints passes.
procedure_text:
  - The program runs the test one time.
  - It must find no failure.
failing_example:
  - A test that never runs.
`

// The reporter takes a verdict only from the Action of a test's own end event, pass, fail or
// skip, and never from a line of its output. In ownlines.jsonl a test prints, with no marker,
// go test's pass line of its own name and then fails; in plainlines.jsonl TestFails fails, and
// then TestPrinter prints, with no marker, a pass line of TestFails, a pass line of TestGhost,
// which never ran, PASS, and an ok line of the package, whose run failed. Each report is a run
// without -v, the form the reader reads. So the two tests that failed get fail, and the check of
// TestGhost gets no result. A reporter that read the text, a pass for each test named in a
// `--- PASS:` line of the output, would write pass for all three.
func TestAVerdictIsTheTestsOwnEndEvent(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	spec := t.TempDir()
	writeFile(t, filepath.Join(spec, "printed.yaml"), printedLinesSpec)
	dir, commit := checkout(t, spec)
	var reports []string
	for _, name := range []string{"ownlines.jsonl", "plainlines.jsonl"} {
		report, err := filepath.Abs(filepath.Join(printedLines, name))
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, "--report", report)
	}
	s := newStub(t)
	got := runReporter(t, binary, dir, s.env("store"),
		slices.Concat([]string{"--dir", ".dispatch/spec", "--job", "go-checks"}, reports, []string{"--project", "ACME", "--dispatch-cli", s.path})...)
	if got.code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
	}
	want := map[string][]string{"prints-its-own-pass-line-then-fails": {"fail"}, "fails-under-a-printed-pass-line": {"fail"}}
	called := map[string][]string{}
	for _, call := range s.calls(t) {
		check := slices.Index(call.args, "--check")
		verdict := slices.Index(call.args, "--verdict")
		if check < 0 || check+1 >= len(call.args) || verdict < 0 || verdict+1 >= len(call.args) {
			t.Fatalf("result call is missing --check or --verdict: %q", call.args)
		}
		called[call.args[check+1]] = append(called[call.args[check+1]], call.args[verdict+1])
	}
	if !maps.EqualFunc(called, want, slices.Equal) {
		t.Errorf("at %s the calls give the checks the verdicts %v, want one call each: %v\nstdout:\n%s", commit, called, want, got.stdout)
	}
	lines := parseLines(t, got.stdout)
	ghost := slices.IndexFunc(lines, func(l line) bool { return l.Check == "never-ran-under-a-printed-pass-line" })
	if ghost < 0 || lines[ghost].Outcome != "absent" || lines[ghost].Exit != nil || lines[ghost].Why != whyNotRun {
		t.Errorf("the check of the test that never ran is not absent with no call and why %q:\n%s", whyNotRun, got.stdout)
	}
}
