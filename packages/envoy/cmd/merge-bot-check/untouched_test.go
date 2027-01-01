package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func ranStep(name, conclusion string) runStep {
	return runStep{Name: name, Status: "completed", Conclusion: new(conclusion)}
}

func checkRunURL(id string) string {
	return "https://api.github.com/repos/acme/widgets/check-runs/" + id
}

func legSteps(verdict string) []runStep {
	return []runStep{ranStep("Set up job", "success"), ranStep("Run this leg's ordinary bazel test", "success"),
		ranStep("Keep this leg's evidence", "success"), ranStep("Judge this leg", verdict), ranStep("Keep the failed targets", "success")}
}

const aTestFile = `{"version":2,"complete":true,"global_names":["MODULE.bazel","go.mod"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","docs"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go",".github/workflows/ci.yaml"]}]}`

func untouchedFixture() untouchedRecord {
	return untouchedRecord{
		Repo: "acme/widgets", Run: 100, Self: 1,
		Jobs: []runJob{
			{Name: "targets", Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL("10"), Steps: []runStep{ranStep("Select", "success")}},
			{Name: "test-arm64 (1)", Status: "completed", Conclusion: new("failure"), CheckRunURL: checkRunURL("11"), Steps: legSteps("failure")},
			{Name: "test-arm64 (2)", Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL("12"), Steps: legSteps("success")},
			{Name: "ci-ok", Status: "in_progress", CheckRunURL: checkRunURL("1"), Steps: []runStep{ranStep("Set up job", "success")}},
		},
		Artifacts:     []string{"bazel-bep-test-arm64-1", "bazel-failed-11", "ci-targets"},
		FailedTargets: map[string]json.RawMessage{"11": json.RawMessage(aTestFile)},
		Change:        groupChange{Base: "base", Head: "head", Files: []string{"docs/guide.md"}},
	}
}

func runUntouched(t *testing.T, r untouchedRecord) (int, string) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"untouched", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// The check passes only where the group's change reaches no failed target, and the bot would
// merge the group. A fault of the build service names no member where the change does not reach
// its target, as with the exact mark the writer gives it; where the change edits the target's
// BUILD file, the fault's cause is unknown, and the check fails.
func TestUntouchedPassesOnlyAFailureNoChangeReaches(t *testing.T) {
	t.Parallel()
	service := strings.Replace(strings.Replace(aTestFile, `"status":"FAILED"`,
		`"status":"FAILED_TO_BUILD","class":"spawn.REMOTE_CACHE_EVICTED","infrastructure":true,"log":"a/a.go: cache miss"`, 1),
		`"complete":true`, `"complete":true,"infrastructure":"//a:a_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)"`, 1)
	for _, tc := range []struct {
		name  string
		edit  func(*untouchedRecord)
		code  int
		fault string
	}{
		{"a failure no change reaches", func(*untouchedRecord) {}, 0, "//a:a_test (FAILED): the group's change does not reach it"},
		{"the change edits an input", func(r *untouchedRecord) { r.Change.Files = []string{"a/a.go"} }, 1, "reaches a failed target"},
		{"the change edits a file CI executes", func(r *untouchedRecord) { r.Change.Files = []string{".github/workflows/ci.yaml"} }, 1, "reaches a failed target"},
		{"the change edits a global file", func(r *untouchedRecord) { r.Change.Files = []string{"bazel/go/defs.bzl"} }, 1, "reaches a failed target"},
		{"the change removes a file of the target's package", func(r *untouchedRecord) {
			r.Change.Files, r.Change.Removed = nil, []string{"a/testdata/case.json"}
		}, 1, "reaches a failed target"},
		{"a sibling leg was cancelled", func(r *untouchedRecord) {
			r.Jobs = append(r.Jobs, runJob{Name: "test-arm64 (3)", Status: "completed", Conclusion: new("cancelled"), CheckRunURL: checkRunURL("13"), Steps: legSteps("cancelled")})
		}, 1, "cancelled"},
		{"the leg failed in another step too", func(r *untouchedRecord) {
			r.Jobs[1].Steps = append(r.Jobs[1].Steps, ranStep("Check the graph, its inputs, the image triggers and the Go test name lists", "failure"))
		}, 1, "unknown"},
		{"the leg uploaded no file", func(r *untouchedRecord) { r.Artifacts = []string{"bazel-bep-test-arm64-1", "ci-targets"} }, 1, "unknown"},
		{"a job with no file failed", func(r *untouchedRecord) {
			r.Jobs = append(r.Jobs, runJob{Name: "envoy-go / envoy-go (leg 5)", Status: "completed", Conclusion: new("failure"), CheckRunURL: checkRunURL("14"), Steps: []runStep{ranStep("Unit test envoy Go package", "failure")}})
		}, 1, "unknown"},
		{"the file is incomplete", func(r *untouchedRecord) {
			r.FailedTargets["11"] = json.RawMessage(strings.Replace(aTestFile, `"complete":true`, `"complete":false`, 1))
		}, 1, "incomplete"},
		{"the verdict timed out", func(r *untouchedRecord) { r.Jobs[1].Steps = legSteps("timed_out") }, 1, "unknown"},
		{"a target failed to build for a fault of the build service", func(r *untouchedRecord) {
			r.FailedTargets["11"] = json.RawMessage(strings.Replace(aTestFile, `"status":"FAILED"`,
				`"status":"FAILED_TO_BUILD","class":"spawn.REMOTE_CACHE_EVICTED","infrastructure":true,"log":"a/a.go: cache miss"`, 1))
		}, 0, "//a:a_test (FAILED_TO_BUILD): it names no member: it failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)"},
		{"a marked fault of the build service the change does not reach", func(r *untouchedRecord) {
			r.FailedTargets["11"] = json.RawMessage(service)
		}, 0, "every failed target of run 100 is one the group's change from base does not reach"},
		{"a marked fault of the build service whose BUILD file the change edits", func(r *untouchedRecord) {
			r.FailedTargets["11"], r.Change.Files = json.RawMessage(service), []string{"a/BUILD.bazel"}
		}, 1, "unknown"},
		{"a target failed to build when its action timed out", func(r *untouchedRecord) {
			r.FailedTargets["11"] = json.RawMessage(strings.Replace(aTestFile, `"status":"FAILED"`,
				`"status":"FAILED_TO_BUILD","class":"spawn.TIMEOUT","infrastructure":true,"log":"a/a.go: timed out"`, 1))
		}, 1, "unknown"},
		{"Bazel exited for a fault of the build service", func(r *untouchedRecord) {
			r.FailedTargets["11"] = json.RawMessage(strings.Replace(aTestFile, `"complete":true`,
				`"complete":false,"infrastructure":"Bazel exited 36, none of 0, 1 and 3","infrastructure_exit":36,"executed_files":[],"leg_defects":["the verdict is FAIL, complete false: BuildFinished exit 36"]`, 1))
		}, 1, "has no result"},
		{"a job is still running", func(r *untouchedRecord) {
			r.Jobs = append(r.Jobs, runJob{Name: "pr-title", Status: "in_progress", CheckRunURL: checkRunURL("15")})
		}, 1, "unknown"},
		{"no job was read", func(r *untouchedRecord) { r.Jobs = nil }, 3, "enumerated nothing"},
		{"the check ID does not identify the aggregate", func(r *untouchedRecord) { r.Self = 11 }, 3, "not uniquely the configured verdict job"},
		{"the change lists no file", func(r *untouchedRecord) { r.Change.Files = nil }, 3, "lists no file"},
		{"a listed file was not read", func(r *untouchedRecord) { delete(r.FailedTargets, "11") }, 3, "was not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := untouchedFixture()
			tc.edit(&r)
			code, text := runUntouched(t, r)
			if code != tc.code || !strings.Contains(text, tc.fault) {
				t.Fatalf("exit %d, want %d naming %q:\n%s", code, tc.code, tc.fault, text)
			}
			if (code == 0) != strings.Contains(text, "PASS: untouched") {
				t.Fatalf("exit %d and PASS disagree:\n%s", code, text)
			}
		})
	}
}

// A failed test of a job that Bazel ended as interrupted (exit 8) has no result, and the group's
// change was not compared with it: the check says so for that test, and never that the change does
// not reach it, even where the change edits the test's own BUILD file. A job that Bazel ended for
// another fault of the build service, here exit 36, has no result only where the change reaches
// none of its failed tests: where the change edits the test's BUILD file, the exit's cause is
// unknown.
func TestUntouchedComparesNoChangeWithAJobThatHasNoResult(t *testing.T) {
	t.Parallel()
	exited := func(exit int) untouchedRecord {
		r := untouchedFixture()
		r.Change.Files = []string{"a/BUILD.bazel"}
		r.FailedTargets["11"] = json.RawMessage(strings.Replace(aTestFile, `"complete":true`,
			fmt.Sprintf(`"complete":false,"infrastructure":"Bazel exited %d, none of 0, 1 and 3","infrastructure_exit":%d,"executed_files":[],"leg_defects":["the verdict is FAIL, complete false: BuildFinished exit %d"]`, exit, exit, exit), 1))
		return r
	}
	code, text := runUntouched(t, exited(8))
	if code != 1 || !strings.Contains(text, "//a:a_test (FAILED): its job has no result") || !strings.Contains(text, "has no result: its Bazel ended") ||
		strings.Contains(text, "does not reach it") {
		t.Fatalf("exit 8: exit %d, want 1 naming the test of a job with no result, and no reach:\n%s", code, text)
	}
	code, text = runUntouched(t, exited(36))
	if code != 1 || !strings.Contains(text, "the failures' cause is unknown") || !strings.Contains(text, "Bazel exited 36") || strings.Contains(text, "has no result") {
		t.Fatalf("exit 36: exit %d, want 1 naming an unknown cause that copies the exit, and no job with no result:\n%s", code, text)
	}
}

func TestUntouchedStagingKeepsTheStagingVerdictsRule(t *testing.T) {
	t.Parallel()
	r := untouchedFixture()
	r.Staging = true
	if code, text := runUntouched(t, r); code != 0 {
		t.Fatalf("exit %d:\n%s", code, text)
	}
}

func TestUntouchedBindsTheAttemptBeforeReadingJobs(t *testing.T) {
	const runPath = "/repos/acme/widgets/actions/runs/100/attempts/1"
	config := writeAuditActions(t, `{"workflow":"group-checks.yml","verdictJob":"Finish evaluating","failedTargetsStep":"Judge this leg"}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != runPath {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"id":100,"run_attempt":1,"event":"merge_group","path":".github/workflows/unrelated.yml"}`)
	}))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"untouched", "--actions-config", config, "--repo", "acme/widgets", "--run", "100", "--self", "1", "--base", "fixture", "--github-api", server.URL}, &stdout, &stderr)
	checkResult(t, fixtureCase{"wrong-workflow", 3, "run 100 needs attempt 1 of .github/workflows/group-checks.yml"}, code, stdout.String()+stderr.String())
}

func TestUntouchedCanRecordTheHistoricalSelector(t *testing.T) {
	r := untouchedFixture()
	r.Jobs[3].Name = "Finish evaluating"
	input, output := filepath.Join(t.TempDir(), "old.json"), filepath.Join(t.TempDir(), "new.json")
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, b, 0o600); err != nil {
		t.Fatal(err)
	}
	config := writeAuditActions(t, `{"workflow":"group-checks.yml","verdictJob":"Finish evaluating","failedTargetsStep":"Judge this leg"}`)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"untouched", "--from-file", input, "--actions-config", config, "--record", output}, &stdout, &stderr)
	const witness = "//a:a_test (FAILED): the group's change does not reach it"
	checkResult(t, fixtureCase{"old", 0, witness}, code, stdout.String()+stderr.String())
	stdout.Reset()
	stderr.Reset()
	code = run(t.Context(), []string{"untouched", "--from-file", output}, &stdout, &stderr)
	checkResult(t, fixtureCase{"new", 0, witness}, code, stdout.String()+stderr.String())
}

func TestDiffChangeListsEveryChangedPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("a/kept.go", "package a\n")
	write("a/moved.go", "package a\n// moved\n")
	write("b/gone.txt", "gone\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")
	write("a/kept.go", "package a\n// changed\n")
	if err := os.Remove(filepath.Join(dir, "b/gone.txt")); err != nil {
		t.Fatal(err)
	}
	write("c/new.go", "package c\n")
	git("mv", "a/moved.go", "c/moved.go")
	git("add", "-A")
	git("commit", "-q", "-m", "head")
	change, err := diffChange(dir, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(change.Files, []string{"a/kept.go", "c/moved.go", "c/new.go"}) ||
		!slices.Equal(change.Added, []string{"c/moved.go", "c/new.go"}) ||
		!slices.Equal(change.Removed, []string{"a/moved.go", "b/gone.txt"}) {
		t.Fatalf("change %+v: a rename must read as a removed and an added path", change)
	}
	if _, err := diffChange(dir, "0000000000000000000000000000000000000000", "HEAD"); err == nil {
		t.Fatal("a base the repository does not hold read as a change")
	}
}
