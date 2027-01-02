package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// replayGoalFlags replays r with only the flags given: no --actions-config and no
// --main-record-workflow unless they are among them.
func replayGoalFlags(t *testing.T, r *goalRecord, raw func(map[string]any), flags ...string) goalReplay {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	raw(m)
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"goal", "--from-file", path}, flags...), &stdout, &stderr)
	return goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// withoutActions is a record read with no Actions settings and no main-record workflow, as the
// v155 run line reads: goal --repo R --from T --days 7.
func withoutActions(edit func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		edit(m)
		delete(m, "actions")
		delete(m, "main_record_workflow")
		m["runs"] = []any{}
	}
}

// The v155 run line names no --actions-config. A week whose groups the build service tested needs
// no Actions settings, so it is judged in full. A group GitHub tested fails (a) without them, since
// Dispatch records no run of main for it, and exits 1; its staging run, read through the Actions
// settings, decides only (b), which is UNKNOWN naming --actions-config.
func TestGoalJudgesABuildServiceWeekWithNoActionsSettings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		raw   func(map[string]any)
		code  int
		line  string
		judge func(*testing.T, *goalRecord, goalReplay, fixtureCase)
	}{
		{"build-service-week", withoutActions(goalTestedBy("build", []any{goalMainRun("landed-c", "2026-12-09T07:00:30Z", "passed", "")})), 0,
			goalRunAfter + "the build service's run of main at landed-c, launched 2026-12-09T07:00:30Z, passed",
			func(t *testing.T, _ *goalRecord, g goalReplay, want fixtureCase) { checkGoalReplay(t, g, want) }},
		{"github-tested-week", withoutActions(goalTestedBy("github", nil)), 3, "supply --actions-config", checkGoalWeekReplay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			r.Actions, r.MainRecordWorkflow = nil, ""
			tc.judge(t, r, replayGoalFlags(t, r, tc.raw), fixtureCase{tc.name, tc.code, tc.line})
		})
	}
}

// The live run line, goal --repo R --from T --days 7, reads past its start with no
// --actions-config: here GitHub's stand-in refuses the reads after the repository, and that
// refusal, not a missing flag, is what the run reports.
func TestGoalRunLineNeedsNoActionsConfig(t *testing.T) {
	const branch = "main"
	from := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	dir := goalGitRepoOn(t, branch, []struct {
		subject string
		at      time.Time
	}{{"the repository's start (#1)", from.Add(-30 * 24 * time.Hour)}, {"work (#2)", from.Add(time.Hour)}})
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets" {
			_, _ = fmt.Fprintf(w, `{"full_name":"acme/widgets","default_branch":%q}`, branch)
			return
		}
		http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", from.Format(time.RFC3339), "--days", "7", "--github-api", server.URL}, &stdout, &stderr)
	report := stdout.String() + stderr.String()
	if code != 3 || strings.Contains(report, "--actions-config") || !strings.Contains(report, "HTTP 403") {
		t.Fatalf("exit %d: %s; want exit 3 naming the refused read (HTTP 403), not --actions-config", code, report)
	}
}
