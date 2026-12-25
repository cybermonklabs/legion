package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func replayRecord(t *testing.T, sub string, r map[string]any) (int, string) {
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
	code := run(t.Context(), []string{sub, "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func recordDelete(r map[string]any, key string, path ...any) {
	delete(stackValue(r, path...).(map[string]any), key)
}

// Each case is build-run's pass.json with one planted fault, so the rule it names is the only one
// that can decide it. Parts: 0 builds //a:a_test and //a:lib, 1 tests //b:b_test and //c:c_test.
// Jobs: 0 plan, 1 and 2 the parts.
func TestBuildRunFromFile(t *testing.T) {
	t.Parallel()
	const other = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "run 01a2a77e-4500-7000-8000-000000000001/1: staging commit"},
		{"bep-names-other-commit", func(r map[string]any) { stackSet(r, other, "group", "parts", 0, "bep", "commit") }, 1,
			`part mbb-01a2a77e-1-k3x9q2-p1's BEP names commit "` + other + `", not the staging commit`},
		{"bep-names-other-base", func(r map[string]any) { stackSet(r, other, "group", "parts", 1, "bep", "base") }, 1,
			`part mbb-01a2a77e-1-k3x9q2-p2's BEP names base "` + other + `", not the staging's base`},
		{"staged-base-bytes-differ", func(r map[string]any) { stackSet(r, "3d3d", "base_files", "go.mod") }, 1,
			"staged go.mod with SHA-256 af1d4f29"},
		{"staged-file-absent-at-base", func(r map[string]any) { stackSet(r, "", "base_files", "MODULE.bazel") }, 1,
			"part mbb-01a2a77e-1-k3x9q2-p1 staged MODULE.bazel, which the base commit"},
		{"test-left-out", func(r map[string]any) { recordDelete(r, "//c:c_test", "group", "parts", 1, "bep", "tests") }, 1,
			"the run: no part tested //c:c_test, a test of //..."},
		{"non-test-left-out", func(r map[string]any) { stackSet(r, []any{"//a:a_test"}, "group", "parts", 0, "bep", "built") }, 1,
			"the run: no part built //a:lib, a target of //..."},
		{"size-filter", func(r map[string]any) { stackSet(r, []any{"small,medium"}, "group", "parts", 1, "bep", "size_filters") }, 1,
			"part mbb-01a2a77e-1-k3x9q2-p2's Bazel command holds the size filter --test_size_filters=small,medium"},
		{"audit-row-of-another-instance", func(r map[string]any) { stackSet(r, "uid-replacement", "group", "audit", 1, "uid") }, 1,
			"Job mbb-01a2a77e-1-k3x9q2-p1's audit rows create UID uid-replacement, not the UID uid-mbb-01a2a77e-1-k3x9q2-p1 that the journal holds"},
		{"audit-row-of-another-principal", func(r map[string]any) { stackSet(r, "someone@example.com", "group", "audit", 0, "principal") }, 1,
			"was created by someone@example.com, not Dispatch's principal"},
		{"cache-uploads-off-other-key", func(r map[string]any) {
			stackSet(r, "false", "cache", "first", "options", "remote_upload_local_results")
		}, 1,
			"the first run of the planted pair has remote uploads off"},
		{"cache-first-run-hit", func(r map[string]any) {
			stackSet(r, map[string]any{"status": "PASSED", "ran": false, "cached": true, "remote": true}, "cache", "first", "tests", "//planted:fresh_test")
		}, 1, "the first run of the planted pair hit the key of //planted:fresh_test: the key was not fresh"},
		{"cache-second-run-executed", func(r map[string]any) {
			stackSet(r, map[string]any{"status": "PASSED", "ran": true, "cached": false, "remote": false}, "cache", "second", "tests", "//planted:fresh_test")
		}, 1, "the second run of the planted pair executed //planted:fresh_test"},
		{"passed-while-job-failed", func(r map[string]any) { stackSet(r, "failed", "push", "build", "jobs", 2, "end") }, 1,
			`the run: Dispatch read the run as passed while Job mbb-01a2a77e-1-k3x9q2-p2 ended "failed"`},
		{"passed-while-bazel-failed", func(r map[string]any) { stackSet(r, 3, "group", "parts", 0, "exit") }, 1,
			"the run: the journal records passed, but its parts' Bazel exits give failed"},
		{"actions-run-on-build-ref", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"id": 77, "path": ".github/workflows/ci.yaml"}}, "actions_runs")
		}, 1, "GitHub Actions run 77 (.github/workflows/ci.yaml) ran on automation/merge-bot-build/"},
		{"landed-without-main-run", func(r map[string]any) { stackSet(r, []any{}, "main_runs") }, 1,
			"the journal holds no accepted full run of " + sha("c0c0") + ", the commit that the group's last merge made"},
		{"main-run-of-another-commit", func(r map[string]any) { stackSet(r, other, "main_runs", 0, "commit") }, 1,
			"the journal holds no accepted full run of"},
		{"main-run-not-dispatchs-job", func(r map[string]any) { stackSet(r, "someone@example.com", "main_runs", 0, "audit", 1, "principal") }, 1,
			"Job mbb-01a2a77e-m-p7w2r5-p1 (UID uid-mbb-01a2a77e-m-p7w2r5-p1) was created by someone@example.com"},
		{"main-run-target-left-out", func(r map[string]any) { recordDelete(r, "//c:c_test", "main_runs", 0, "parts", 1, "bep", "tests") }, 1,
			"no part tested //c:c_test, a test of //..."},
		{"main-run-outcome-differs", func(r map[string]any) { stackSet(r, "failed", "main_runs", 0, "build", "result", "outcome") }, 1,
			"the journal records failed, but its parts' Bazel exits give passed"},
		{"jobs-unread", func(r map[string]any) { stackSet(r, nil, "push") }, 3, "the build-service run 01a2a77e-4500-7000-8000-000000000001/1 was not read"},
		{"objects-unread", func(r map[string]any) { stackSet(r, nil, "group", "parts", 0, "bep") }, 3, "part mbb-01a2a77e-1-k3x9q2-p1's BEP was not read whole"},
		{"audit-unread", func(r map[string]any) { stackSet(r, nil, "group", "audit") }, 3, "the run: the audit rows of its Jobs were not read"},
		{"audit-row-missing", func(r map[string]any) { stackDrop(r, 2, "group", "audit") }, 3, "the run: no audit row names Job mbb-01a2a77e-1-k3x9q2-p2"},
		{"no-query-list", func(r map[string]any) { stackSet(r, nil, "query") }, 3, "no list of //... at its commit was given (--query-file)"},
		{"no-cache-pair", func(r map[string]any) { stackSet(r, nil, "cache") }, 3, "the cache arm has no planted pair"},
		{"not-landed", func(r map[string]any) { stackSet(r, nil, "landed") }, 3, "the journal holds no confirmed merge of staging"},
		{"github-tester", func(r map[string]any) { stackSet(r, "github", "staging", "tester") }, 3, `was tested by "github", not the build service`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "build-run", "pass")
			if tc.edit != nil {
				tc.edit(r)
			}
			code, text := replayRecord(t, "build-run", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}
