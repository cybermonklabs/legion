package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// The reports in testdata are what go test -json wrote, not text written by hand, and
// testdata/probe/make-reports.sh makes report.jsonl, killed.jsonl and cached.jsonl again from the
// packages of testdata/probe/cases.
// testdata/report.jsonl is `go test -json -count=1 -trimpath -timeout 5s ./...` over a module,
// example.com/acme/probe, of four packages: claims, where one test passes, one fails and one
// skips; slow, where one test passes and one sleeps for 30 s, so go test stops it at the 5 s time
// limit; broken, whose test file does not build; and twice, which defines one test name in
// package twice and in package twice_test. testdata/killed.jsonl is go test of the sleeping test
// alone, with a time limit of 10 minutes, killed with SIGKILL once it logged its first line, as
// the end of a job kills it: the report stops after that line. testdata/cached.jsonl is the second
// of two runs of slow's passing test, which go test replayed from its test cache, its summary line
// reading "(cached)" in place of the elapsed time. testdata/spec
// holds one check for each of those tests, one check of a test the report does not hold, one
// check of runner bun, and one check of another job.

// job is the job that the checks of testdata/spec name, all but a-read-of-one-claim-ends-in-time.
const job = "go-checks"

// TestOnlyTheChecksOfTheJobArePlanned plans the checks of testdata/spec for go-checks: each check
// that names go-checks is planned, in the tree's order, and the check of web-checks is not, though
// its test ran and passed in the report.
func TestOnlyTheChecksOfTheJobArePlanned(t *testing.T) {
	t.Parallel()
	var got []string
	for _, p := range planReports(specTree(t), job, readReport(t, "report.jsonl")) {
		got = append(got, p.Check)
	}
	want := []string{
		"a-read-of-many-claims-ends-in-time", "the-build-reads-the-claim", "the-claim-has-one-name",
		"the-claim-stays-after-a-restart", "the-daemon-waits-for-the-database", "the-lock-stays-after-a-restart",
		"the-owner-stays-after-a-restart", "the-page-shows-the-claim",
	}
	if !slices.Equal(got, want) {
		t.Errorf("planned checks = %q, want %q", got, want)
	}
	got = nil
	for _, p := range planReports(specTree(t), "web-checks", readReport(t, "report.jsonl")) {
		got = append(got, p.Check+" "+p.Outcome)
	}
	if want := []string{"a-read-of-one-claim-ends-in-time pass"}; !slices.Equal(got, want) {
		t.Errorf("web-checks plans %q, want %q", got, want)
	}
}

// TestEachCheckHasTheOutcomeOfItsTest plans each check of go-checks over the report and holds it
// to what its test did there.
func TestEachCheckHasTheOutcomeOfItsTest(t *testing.T) {
	t.Parallel()
	ran := readReport(t, "report.jsonl")
	planned := map[string]Planned{}
	for _, p := range planReports(specTree(t), job, ran) {
		planned[p.Check] = p
	}
	output := func(pkg, test string) string {
		t.Helper()
		i := slices.IndexFunc(ran, func(o specgraph.TestOutcome) bool {
			return o.Package == "example.com/acme/probe/"+pkg && o.Test == test
		})
		if i < 0 {
			t.Fatalf("the report holds no run of %s %s", pkg, test)
		}
		return ran[i].Output
	}
	for _, row := range []struct {
		name, check string
		want        Planned
		// observed is a line that the test's output, and so Observed, must hold.
		observed string
	}{
		{"one matching entry that passed gives its pass and its output", "the-claim-stays-after-a-restart", Planned{
			Test: "example.com/acme/probe/claims TestTheClaimStaysAfterARestart", Outcome: "pass",
			Observed: output("claims", "TestTheClaimStaysAfterARestart"),
		}, "--- PASS: TestTheClaimStaysAfterARestart"},
		{"one matching entry that failed gives its failure and its output", "the-owner-stays-after-a-restart", Planned{
			Test: "example.com/acme/probe/claims TestTheOwnerStaysAfterARestart", Outcome: "fail",
			Observed: output("claims", "TestTheOwnerStaysAfterARestart"),
		}, "--- FAIL: TestTheOwnerStaysAfterARestart"},
		{"a test that go test stopped at its time limit could not run, and did not fail", "a-read-of-many-claims-ends-in-time", Planned{
			Test: "example.com/acme/probe/slow TestTheSlowReadEnds", Outcome: "could_not_run",
			Observed: output("slow", "TestTheSlowReadEnds"),
			Why:      "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends",
		}, "panic: test timed out after 5s"},
		{"a skipped test gives a skip", "the-daemon-waits-for-the-database", Planned{
			Test: "example.com/acme/probe/claims TestTheWaitIsSkipped", Outcome: "skip",
			Observed: output("claims", "TestTheWaitIsSkipped"), Why: "the test skipped at this commit",
		}, "--- SKIP: TestTheWaitIsSkipped"},
		{"a test the report does not hold is absent", "the-lock-stays-after-a-restart", Planned{
			Test: "example.com/acme/probe/claims TestTheLockStaysAfterARestart", Outcome: "absent",
			Why: "the test did not run at this commit",
		}, ""},
		{"a test of a package that did not build is absent", "the-build-reads-the-claim", Planned{
			Test: "example.com/acme/probe/broken TestTheBuildReadsTheClaim", Outcome: "absent",
			Why: "the test did not run at this commit",
		}, ""},
		{"two matching entries are two tests", "the-claim-has-one-name", Planned{
			Test: "example.com/acme/probe/twice TestTheNameRunsTwice", Outcome: "two_tests",
			Why: "the report holds 2 runs of the test, and a result is the result of one test",
		}, ""},
		{"a test of runner bun is absent, and the reason names the runner", "the-page-shows-the-claim", Planned{
			Test: "packages/web/src/claims.test.ts", Outcome: "absent",
			Why: whyBun,
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.want.Check = row.check
			if got := planned[row.check]; got != row.want {
				t.Errorf("planReports gives %+v\nwant %+v", got, row.want)
			}
			if row.observed != "" && !strings.Contains(row.want.Observed, row.observed) {
				t.Errorf("the output of %s holds no %q, so the fixture does not show the case", row.check, row.observed)
			}
		})
	}
}

// TestATestTheJobsEndKilledCouldNotRun plans the sleeping test's check over the report that the
// end of the job cut after the test started: the test could not run, and its result is written,
// never as a failure.
func TestATestTheJobsEndKilledCouldNotRun(t *testing.T) {
	t.Parallel()
	ran := readReport(t, "killed.jsonl")
	var got []Planned
	for _, p := range planReports(specTree(t), job, ran) {
		if p.Check == "a-read-of-many-claims-ends-in-time" {
			got = append(got, p)
		}
	}
	want := []Planned{{
		Check: "a-read-of-many-claims-ends-in-time", Test: "example.com/acme/probe/slow TestTheSlowReadEnds",
		Outcome: "could_not_run", Observed: "=== RUN   TestTheSlowReadEnds\n    slow_test.go:13: the read starts\n",
		Why: "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends",
	}}
	if !slices.Equal(got, want) {
		t.Errorf("planReports gives %+v\nwant %+v", got, want)
	}
	if !recorded(want[0].Outcome) {
		t.Errorf("a check whose test could not run is not recorded, want a result")
	}
}

// TestATestOfAPackageReplayedFromTheCacheKeepsItsOutcome plans the check of web-checks over the
// report whose package go test replayed from its test cache. A build tool's reuse of an unchanged
// run of the test counts as a run at the commit (The Spec R48), so the outcome is the pass that go
// test replayed, with no why, and the check gets its result. The report must hold go test's
// summary line of a replay, or the row would read a fresh run and prove nothing about a replay.
func TestATestOfAPackageReplayedFromTheCacheKeepsItsOutcome(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile(filepath.Join("testdata", "cached.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), `"Output":"ok  \texample.com/acme/probe/slow\t(cached)\n"`) {
		t.Fatalf("testdata/cached.jsonl holds no summary line of a package go test replayed from its test cache")
	}
	ran := readReport(t, "cached.jsonl")
	got := planReports(specTree(t), "web-checks", ran)
	want := []Planned{{
		Check: "a-read-of-one-claim-ends-in-time", Test: "example.com/acme/probe/slow TestTheQuickReadEnds",
		Outcome: "pass", Observed: "=== RUN   TestTheQuickReadEnds\n    slow_test.go:9: the read ended in 1 ms\n--- PASS: TestTheQuickReadEnds (0.00s)\n",
	}}
	if !slices.Equal(got, want) {
		t.Errorf("planReports gives %+v\nwant %+v", got, want)
	}
	if !recorded(want[0].Outcome) {
		t.Errorf("a check whose test go test replayed from its cache is not recorded, want a result")
	}
}

// TestAModelsCheckHasTheOutcomeOfItsProperty plans three checks of runner models over a report in
// the models command's form (tests/models/README.md, "Command"): each property is test <property>
// of package models:<model id>, so the check of each property the report holds gets that entry's
// outcome and output, and the check of a property it does not hold is absent.
func TestAModelsCheckHasTheOutcomeOfItsProperty(t *testing.T) {
	t.Parallel()
	// internal/dispatch/specgraph/testdata/models/report.jsonl, the command's report of the
	// fixture model, with each verdict line cut after its result and bothEntered's made a failure.
	report := strings.Join([]string{
		`{"Package": "models:fixture", "Action": "start"}`,
		`{"Package": "models:fixture", "Test": "mutex", "Action": "run"}`,
		`{"Package": "models:fixture", "Test": "mutex", "Action": "output", "OutputType": "frame", "Output": "=== RUN   mutex\n"}`,
		`{"Package": "models:fixture", "Test": "mutex", "Action": "output", "Output": "PASS fixture mutex simulate: no violation of mutex found\n"}`,
		`{"Package": "models:fixture", "Test": "mutex", "Action": "output", "OutputType": "frame", "Output": "--- PASS: mutex (0.00s)\n"}`,
		`{"Package": "models:fixture", "Test": "mutex", "Action": "pass", "Elapsed": 0}`,
		`{"Package": "models:fixture", "Test": "bothEntered", "Action": "run"}`,
		`{"Package": "models:fixture", "Test": "bothEntered", "Action": "output", "OutputType": "frame", "Output": "=== RUN   bothEntered\n"}`,
		`{"Package": "models:fixture", "Test": "bothEntered", "Action": "output", "Output": "FAIL fixture bothEntered simulate: bothEntered was not observed\n"}`,
		`{"Package": "models:fixture", "Test": "bothEntered", "Action": "output", "OutputType": "frame", "Output": "--- FAIL: bothEntered (0.00s)\n"}`,
		`{"Package": "models:fixture", "Test": "bothEntered", "Action": "fail", "Elapsed": 0}`,
		`{"Package": "models:fixture", "Action": "fail", "Elapsed": 0}`,
	}, "\n") + "\n"
	ran, err := specgraph.ReadGoTestJSON(strings.NewReader(report))
	if err != nil {
		t.Fatal(err)
	}
	check := func(id, selector string) specgraph.Check {
		return specgraph.Check{ID: id, Procedure: specgraph.ProcedureProgram,
			Test: &specgraph.Test{Runner: "models", Selector: selector, Job: "formal-models"}}
	}
	tree := specgraph.Tree{Checks: []specgraph.Check{
		check("one-holder-at-a-time", "fixture mutex"),
		check("both-can-enter-in-turn", "fixture bothEntered"),
		check("the-lock-agrees-with-go", "fixture lockAgrees"),
	}}
	got := planReports(tree, "formal-models", ran)
	want := []Planned{
		{Check: "one-holder-at-a-time", Test: "fixture mutex", Outcome: "pass",
			Observed: "=== RUN   mutex\nPASS fixture mutex simulate: no violation of mutex found\n--- PASS: mutex (0.00s)\n"},
		{Check: "both-can-enter-in-turn", Test: "fixture bothEntered", Outcome: "fail",
			Observed: "=== RUN   bothEntered\nFAIL fixture bothEntered simulate: bothEntered was not observed\n--- FAIL: bothEntered (0.00s)\n"},
		{Check: "the-lock-agrees-with-go", Test: "fixture lockAgrees", Outcome: "absent", Why: whyNotRun},
	}
	if !slices.Equal(got, want) {
		t.Errorf("planReports gives %+v\nwant %+v", got, want)
	}
}

// specTree is the tree of testdata/spec, which specgraph.Judge must take with no problem.
func specTree(t *testing.T) specgraph.Tree {
	t.Helper()
	tree, problems := specgraph.Judge(filesOf(t, filepath.Join("testdata", "spec")), specgraph.Options{})
	if len(problems) > 0 {
		t.Fatalf("testdata/spec has problems: %+v", problems)
	}
	return tree
}

// filesOf is each file directly in dir by its name, with its content.
func filesOf(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = content
	}
	return files
}

// readReport is testdata/<name> read with specgraph.ReadGoTestJSON.
func readReport(t *testing.T, name string) []specgraph.TestOutcome {
	t.Helper()
	report, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	ran, err := specgraph.ReadGoTestJSON(report)
	if err != nil {
		t.Fatal(err)
	}
	return ran
}
