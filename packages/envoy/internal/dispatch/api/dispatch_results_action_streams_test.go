package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/testtmp"
)

// bazelTestResult is one test result of the Build Event Protocol file that keepGoTestEvents hands
// bazel-test's step: its target's label, and its kind and tags as its targetConfigured event gives
// them; its status, its attempt's duration and its test.log; and how Bazel reused it, nil where
// this invocation executed it.
type bazelTestResult struct {
	label, kind         string
	tags                []string
	status, millis, log string
	reuse               map[string]any
}

// keptGoTestEvents is what bazel-test's step left of a leg: the execution stream and the reused
// stream under its RUNNER_TEMP, the leg's evidence directory, and what the step printed.
type keptGoTestEvents struct {
	events, reused, evidence string
	output                   []byte
}

// keepGoTestEvents runs the run: of bazel-test's step that keeps each Go test target's test2json
// events, read from its action.yml, as leg 3 of envoy-go's unit legs, over a BEP file of results
// and a workspace whose go.mod names the module example.com/acme/probe, with the real go on PATH
// and this process's Go settings. Its RUNNER_TEMP holds none of resultsActionPatternChars, since
// the action reads the two streams through patterns.
func keepGoTestEvents(t *testing.T, results []bazelTestResult) keptGoTestEvents {
	t.Helper()
	text, err := os.ReadFile(resultsActionBazelTestPath)
	if err != nil {
		t.Fatal(err)
	}
	var bazelAction resultsAction
	if err := yaml.Unmarshal(text, &bazelAction); err != nil {
		t.Fatal(err)
	}
	const keepName = "Keep each Go test target's test2json events"
	var keep resultsActionStep
	for _, step := range bazelAction.Runs.Steps {
		if step.Name == keepName {
			keep = step
		}
	}
	if keep.Run == "" {
		t.Fatalf("%s holds no run: of the step %q", resultsActionBazelTestPath, keepName)
	}
	runnerTemp, workspace := testtmp.Without(t, "", resultsActionPatternChars), t.TempDir()
	const job, unit, leg = "envoy-go", "legs", "3"
	out := filepath.Join(runnerTemp, "bazel-test", job+"-"+unit+"-"+leg)
	kept := keptGoTestEvents{events: filepath.Join(runnerTemp, "go-test-events"), reused: filepath.Join(runnerTemp, "go-test-reused")}
	kept.evidence = filepath.Join(kept.events, "bazel", filepath.Base(out))
	for _, dir := range []string{filepath.Join(workspace, "probe"), out, kept.evidence} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, "probe", "go.mod"), []byte("module example.com/acme/probe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var bep strings.Builder
	encode := json.NewEncoder(&bep)
	for _, result := range results {
		configured := map[string]any{"targetKind": result.kind}
		if result.tags != nil {
			configured["tag"] = result.tags
		}
		if err := encode.Encode(map[string]any{
			"id":         map[string]any{"targetConfigured": map[string]any{"label": result.label}},
			"configured": configured,
		}); err != nil {
			t.Fatal(err)
		}
		res := map[string]any{"status": result.status, "testAttemptDurationMillis": result.millis,
			"testActionOutput": []map[string]string{{"name": "test.log", "uri": "file://" + result.log}}}
		maps.Copy(res, result.reuse)
		if err := encode.Encode(map[string]any{
			"id":         map[string]any{"testResult": map[string]any{"label": result.label, "run": 1, "attempt": 1}},
			"testResult": res,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(out, "bep.json"), []byte(bep.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"runner.temp": runnerTemp, "inputs.job": job, "inputs.unit": unit, "inputs.leg": leg}
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", keep.Run)
	cmd.Dir = workspace
	cmd.Env = append(os.Environ(), "RUNNER_TEMP="+runnerTemp, "GITHUB_WORKSPACE="+workspace)
	for _, name := range slices.Sorted(maps.Keys(keep.Env)) {
		value := resultsActionExpression.ReplaceAllStringFunc(keep.Env[name], func(match string) string {
			expression := resultsActionExpression.FindStringSubmatch(match)[1]
			value, ok := values[expression]
			if !ok {
				t.Fatalf("the step %q holds %s, which this test does not resolve", keepName, match)
			}
			return value
		})
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	if kept.output, err = cmd.CombinedOutput(); err != nil {
		t.Fatalf("step %q: %v\n%s", keepName, err, kept.output)
	}
	return kept
}

// executed is each file of the execution stream that the leg's executed.jsonl names, in its
// order, and none where the leg has no executed.jsonl.
func (k keptGoTestEvents) executed(t *testing.T) []string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(k.evidence, "executed.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var named []string
	for line := range strings.Lines(string(text)) {
		var l struct{ Events string }
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("executed.jsonl holds a line that is no JSON object: %q (%v)", line, err)
		}
		named = append(named, l.Events)
	}
	return named
}

// bazelTestLogChars are the characters jq's @tsv escapes, which bazel-test's step reads back with
// read -r: a test.log whose path holds one is a file the step does not find.
const bazelTestLogChars = "\\\t\n"

// testLogPath is the path of a test.log in a directory of the test's own whose path holds none of
// bazelTestLogChars, and writeTestLog writes text there and answers that path.
func testLogPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(testtmp.Without(t, "", bazelTestLogChars), "test.log")
}

func writeTestLog(t *testing.T, text string) string {
	t.Helper()
	path := testLogPath(t)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// jsonlFiles is the name of each regular file of dir whose name ends in .jsonl, in the order of
// their names, and none where dir does not exist.
func jsonlFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".jsonl") {
			names = append(names, entry.Name())
		}
	}
	return names
}

// goTestsIn is each test whose end the go test -json events of the file at path give, as
// "<package> <test>", sorted and once each.
func goTestsIn(t *testing.T, path string) []string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tests []string
	for line := range strings.Lines(string(text)) {
		var e struct{ Action, Package, Test string }
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%s holds a line that is no go test -json event: %q (%v)", path, line, err)
		}
		if e.Test != "" && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip") {
			tests = append(tests, e.Package+" "+e.Test)
		}
	}
	slices.Sort(tests)
	return slices.Compact(tests)
}

// GitHub runs a step of a composite action only where its if: holds, and inputs.<name> of an
// input the action does not declare reads null there, so a term that wants it to equal a
// string never holds: a leg that ran its Go tests then keeps no events, and its results step
// writes nothing. A test leg of a caller gives job, workflow, unit and leg, and each other
// input its default; the subtest below runs the step's run: alone, so this reads its if:.
func resultsActionKeepStepRunsOnATestLeg(t *testing.T) {
	text, err := os.ReadFile(resultsActionBazelTestPath)
	if err != nil {
		t.Fatal(err)
	}
	var bazelAction resultsAction
	if err := yaml.Unmarshal(text, &bazelAction); err != nil {
		t.Fatal(err)
	}
	const keepName = "Keep each Go test target's test2json events"
	var keep *resultsActionStep
	for i := range bazelAction.Runs.Steps {
		if bazelAction.Runs.Steps[i].Name == keepName {
			keep = &bazelAction.Runs.Steps[i]
		}
	}
	if keep == nil {
		t.Fatalf("%s holds no step %q", resultsActionBazelTestPath, keepName)
	}
	given := map[string]string{"job": "envoy-go", "workflow": ".github/workflows/ci-job-envoy-go.yaml", "unit": "legs", "leg": "3"}
	term := regexp.MustCompile(`^inputs\.([A-Za-z0-9_-]+) (==|!=) '([^']*)'$`)
	for part := range strings.SplitSeq(keep.If, "&&") {
		part = strings.TrimSpace(part)
		if part == "always()" {
			continue
		}
		m := term.FindStringSubmatch(part)
		if m == nil {
			t.Fatalf("the step %q runs if: %s, whose term %q this test does not read", keepName, keep.If, part)
		}
		declared, ok := bazelAction.Inputs[m[1]]
		if !ok {
			// null differs from every string.
			if m[2] == "==" {
				t.Errorf("the step %q runs if: %s, and on a test leg its term %q never holds: %s declares no input %s, so inputs.%s reads null", keepName, keep.If, part, resultsActionBazelTestPath, m[1], m[1])
			}
			continue
		}
		value, isGiven := given[m[1]]
		if !isGiven {
			value = declared.Default
		}
		if (value == m[3]) != (m[2] == "==") {
			t.Errorf("the step %q runs if: %s, and on a test leg its term %q is false: inputs.%s reads %q", keepName, keep.If, part, m[1], value)
		}
	}
}

// A result Bazel reused from cache counts as a run of its test at the commit, and no work of
// this invocation: the results step reads it, but the execution stream does not hold it. The
// executed timeout is the control; a reused result whose log is not on disk only warns.
func (s *resultsActionSuite) writesAReusedTargetsVerdict(t *testing.T) {
	whole, err := os.ReadFile(resultsActionReport)
	if err != nil {
		t.Fatal(err)
	}
	var slow strings.Builder
	for event := range strings.Lines(string(whole)) {
		var e struct{ Package, Output string }
		if err := json.Unmarshal([]byte(event), &e); err != nil {
			t.Fatalf("the probe's report holds a line that is no event: %q (%v)", event, err)
		}
		if e.Package == "example.com/acme/probe/slow" {
			slow.WriteString(e.Output)
		}
	}
	remoteLog := testLogPath(t)
	kept := keepGoTestEvents(t, []bazelTestResult{
		{label: "//probe/slow:slow_test", kind: "go_test rule", log: writeTestLog(t, slow.String()), status: "TIMEOUT", millis: "5029"},
		{label: "//probe/claims:claims_test", kind: "go_test rule", status: "PASSED", millis: "35", reuse: map[string]any{"cachedLocally": true},
			log: writeTestLog(t, "=== RUN   TestTheClaimStaysAfterARestart\n--- PASS: TestTheClaimStaysAfterARestart (0.00s)\nPASS\n")},
		{label: "//probe/remote:remote_test", kind: "go_test rule", log: remoteLog, status: "PASSED", millis: "12", reuse: map[string]any{"executionInfo": map[string]any{"cachedRemotely": true}}},
	})
	wantWarning := "::warning::bazel-test: reused result //probe/remote:remote_test (1/0/1) has no test.log at " + remoteLog + ", so the results step gets no run of it\n"
	if string(kept.output) != wantWarning {
		t.Errorf("the step printed\n%s\nwant exactly the one warning\n%s", kept.output, wantWarning)
	}
	const slowFile = "bazel-legs-3-probe-slow-slow_test-1-0-1.jsonl"
	const claimsFile = "bazel-legs-3-probe-claims-claims_test-1-0-1.jsonl"
	executedFiles, reusedFiles := jsonlFiles(t, kept.events), jsonlFiles(t, kept.reused)
	if !slices.Equal(executedFiles, []string{slowFile}) {
		t.Errorf("go-test-events holds the files %q, want only %q", executedFiles, slowFile)
	}
	if named := kept.executed(t); !slices.Equal(named, []string{slowFile}) {
		t.Errorf("executed.jsonl names the files %q, want only %q", named, slowFile)
	}
	if !slices.Equal(reusedFiles, []string{claimsFile}) {
		t.Errorf("go-test-reused holds the files %q, want only %q", reusedFiles, claimsFile)
	}
	for _, name := range reusedFiles {
		if slices.Contains(executedFiles, name) {
			t.Errorf("the file %q is in both the execution and reused streams", name)
		}
	}
	rig, served := s.newRig(t)
	patterns := filepath.Join(kept.events, "*.jsonl") + "\n" + filepath.Join(kept.reused, "*.jsonl")
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": patterns}), true)
	// legFailCheck's test is in neither report, so it is absent and gets no result.
	s.wrote(t, rig, run, "merge_group", s.repo.queue, map[string]string{
		legPassCheck:  "pass " + legsJob + " leg 3",
		legNoEndCheck: "could_not_run " + legsJob + " leg 3",
	})
}

// A Go test target that declares tools is a with_tools_test: an sh_test, of BEP kind sh_test
// rule and tagged wraps-go-test, that runs the go_test it wraps, so its result gives its tests'
// verdicts as a Go test target's does, executed into the execution stream and reused outside
// it. An sh_test without that tag runs no go_test, and its log gives no verdict even where it
// reads as Go test output.
func (s *resultsActionSuite) writesAWrappedTargetsVerdicts(t *testing.T) {
	const wraps = "wraps-go-test"
	kept := keepGoTestEvents(t, []bazelTestResult{
		{label: "//probe/claims:claims_test", kind: "sh_test rule", tags: []string{"no-sandbox", wraps}, status: "FAILED", millis: "41",
			log: writeTestLog(t, "=== RUN   TestTheOwnerStaysAfterARestart\n--- FAIL: TestTheOwnerStaysAfterARestart (0.00s)\nFAIL\n")},
		{label: "//probe/slow:slow_test", kind: "sh_test rule", tags: []string{wraps}, status: "PASSED", millis: "17", reuse: map[string]any{"cachedLocally": true},
			log: writeTestLog(t, "=== RUN   TestTheSlowReadEnds\n--- PASS: TestTheSlowReadEnds (0.00s)\nPASS\n")},
		{label: "//probe/claims:claims_script_test", kind: "sh_test rule", tags: []string{"no-sandbox"}, status: "PASSED", millis: "9",
			log: writeTestLog(t, "=== RUN   TestTheClaimStaysAfterARestart\n--- PASS: TestTheClaimStaysAfterARestart (0.00s)\nPASS\n")},
	})
	executedFiles, reusedFiles := jsonlFiles(t, kept.events), jsonlFiles(t, kept.reused)
	var executedTests, reusedTests []string
	for _, name := range executedFiles {
		executedTests = append(executedTests, goTestsIn(t, filepath.Join(kept.events, name))...)
	}
	for _, name := range reusedFiles {
		reusedTests = append(reusedTests, goTestsIn(t, filepath.Join(kept.reused, name))...)
	}
	if want := []string{"example.com/acme/probe/claims TestTheOwnerStaysAfterARestart"}; len(executedFiles) != 1 || !slices.Equal(executedTests, want) {
		t.Errorf("go-test-events holds the files %q, of the tests %q; want one file, of the tests %q", executedFiles, executedTests, want)
	}
	if named := kept.executed(t); !slices.Equal(named, executedFiles) || len(named) != 1 {
		t.Errorf("executed.jsonl names the files %q, want the one file of go-test-events, %q", named, executedFiles)
	}
	if want := []string{"example.com/acme/probe/slow TestTheSlowReadEnds"}; len(reusedFiles) != 1 || !slices.Equal(reusedTests, want) {
		t.Errorf("go-test-reused holds the files %q, of the tests %q; want one file, of the tests %q", reusedFiles, reusedTests, want)
	}
	rig, served := s.newRig(t)
	patterns := filepath.Join(kept.events, "*.jsonl") + "\n" + filepath.Join(kept.reused, "*.jsonl")
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": patterns}), true)
	// legPassCheck's test ran only in the sh_test that wraps no go_test, so it gets no result.
	s.wrote(t, rig, run, "merge_group", s.repo.queue, map[string]string{
		legFailCheck:  "fail " + legsJob + " leg 3",
		legNoEndCheck: "pass " + legsJob + " leg 3",
	})
}
