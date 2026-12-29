package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Not parallel: the command and its children use the test's PATH.
func TestCIHistoryFromStoredFacts(t *testing.T) {
	const run1 = `{"run_id":41,"run_attempt":1,"name":"Build","status":"completed","conclusion":"failure"}`
	const run2 = `{"run_id":41,"run_attempt":2,"name":"Build","status":"completed","conclusion":"success"}`
	const job1 = `{"run_id":41,"run_attempt":1,"job_id":91,"name":"Test","status":"completed","conclusion":"failure","steps_read":1,"steps":[{"number":1,"name":"Run tests","status":"completed","conclusion":"failure","started_at":"2026-12-28 09:00:00.000","completed_at":"2026-12-28 09:01:00.000"}]}`
	const job2 = `{"run_id":41,"run_attempt":2,"job_id":92,"name":"Test","status":"completed","conclusion":"success"}`
	const run3 = `{"run_id":42,"run_attempt":1,"name":"Build","status":"queued"}`
	const job4 = `{"run_id":44,"run_attempt":3,"job_id":99,"name":"Test","status":"in_progress"}`
	type view struct {
		RunID      uint64 `json:"run_id"`
		AttemptEnd uint32 `json:"run_attempt_end"`
		Attempt    uint32 `json:"run_attempt"`
		JobID      uint64 `json:"job_id"`
		Coverage   string `json:"coverage"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		Reason     string `json:"reason"`
	}
	for _, tc := range []struct {
		name        string
		args        []string
		storeParams []string
		storeAnswer []string
		storeExit   int
		omitStore   bool
		wantExit    int
		wantRows    []view
		wantOutput  string
		wantError   string
	}{
		{
			name: "keeps distinct attempts and steps in a single read",
			args: []string{"41"}, storeParams: []string{"runs=[(41,0)]"}, storeAnswer: []string{run1, job1, run2, job2},
			wantRows: []view{
				{RunID: 41, Attempt: 1, Coverage: "STORED", Status: "completed", Conclusion: "failure"},
				{RunID: 41, Attempt: 1, JobID: 91, Coverage: "STORED", Status: "completed", Conclusion: "failure"},
				{RunID: 41, Attempt: 2, Coverage: "STORED", Status: "completed", Conclusion: "success"},
				{RunID: 41, Attempt: 2, JobID: 92, Coverage: "STORED", Status: "completed", Conclusion: "success"},
			},
			wantOutput: `"name":"Run tests"`,
		},
		{
			name:        "bare run names the missing first attempt",
			args:        []string{"41"},
			storeParams: []string{"runs=[(41,0)]"},
			storeAnswer: []string{run2, job2},
			wantExit:    1,
			wantRows: []view{
				{RunID: 41, Attempt: 1, Coverage: "UNKNOWN", Reason: "no stored run"},
				{RunID: 41, Attempt: 2, Coverage: "STORED", Status: "completed", Conclusion: "success"},
				{RunID: 41, Attempt: 2, JobID: 92, Coverage: "STORED", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:        "workflow window names the missing first attempt",
			args:        []string{"--workflow", ".github/workflows/check.yaml", "--since", "2026-12-28T09:00:00Z", "--until", "2026-12-28T10:00:00Z"},
			storeParams: []string{"workflow=.github/workflows/check.yaml", "since=2026-12-28T09:00:00Z", "until=2026-12-28T10:00:00Z"},
			storeAnswer: []string{run2, job2},
			wantExit:    1,
			wantRows: []view{
				{RunID: 41, Attempt: 1, Coverage: "UNKNOWN", Reason: "no stored run"},
				{RunID: 41, Attempt: 2, Coverage: "STORED", Status: "completed", Conclusion: "success"},
				{RunID: 41, Attempt: 2, JobID: 92, Coverage: "STORED", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:        "bare run reports a long gap without expanding the output",
			args:        []string{"44"},
			storeParams: []string{"runs=[(44,0)]"},
			storeAnswer: []string{`{"run_id":44,"run_attempt":4294967295,"name":"Build","status":"completed","conclusion":"success"}`, `{"run_id":44,"run_attempt":4294967295,"job_id":99,"name":"Test","status":"completed","conclusion":"success"}`},
			wantExit:    1,
			wantRows: []view{
				{RunID: 44, Attempt: 1, AttemptEnd: 4294967294, Coverage: "UNKNOWN", Reason: "no stored run"},
				{RunID: 44, Attempt: 4294967295, Coverage: "STORED", Status: "completed", Conclusion: "success"},
				{RunID: 44, Attempt: 4294967295, JobID: 99, Coverage: "STORED", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:        "marks missing runs, attempts and jobs while keeping observed rows",
			args:        []string{"41/1", "41/3", "42", "43", "44/3"},
			storeParams: []string{"runs=[(41,1),(41,3),(42,0),(43,0),(44,3)]"}, storeAnswer: []string{run1, job1, run3, job4},
			wantExit: 1,
			wantRows: []view{
				{RunID: 41, Attempt: 1, Coverage: "STORED", Status: "completed", Conclusion: "failure"},
				{RunID: 41, Attempt: 1, JobID: 91, Coverage: "STORED", Status: "completed", Conclusion: "failure"},
				{RunID: 41, Attempt: 3, Coverage: "UNKNOWN", Reason: "no stored run"},
				{RunID: 42, Attempt: 1, Coverage: "STORED", Status: "queued"},
				{RunID: 42, Attempt: 1, Coverage: "UNKNOWN", Reason: "no stored jobs"},
				{RunID: 43, Coverage: "UNKNOWN", Reason: "no stored run"},
				{RunID: 44, Attempt: 3, Coverage: "UNKNOWN", Reason: "no stored run"},
				{RunID: 44, Attempt: 3, JobID: 99, Coverage: "STORED", Status: "in_progress"},
			},
		},
		{
			name:        "names an empty workflow window as unknown",
			args:        []string{"--workflow", ".github/workflows/check.yaml", "--since", "2026-12-28T09:00:00Z", "--until", "2026-12-28T10:00:00Z"},
			storeParams: []string{"workflow=.github/workflows/check.yaml", "since=2026-12-28T09:00:00Z", "until=2026-12-28T10:00:00Z"},
			wantExit:    1, wantRows: []view{{Coverage: "UNKNOWN", Reason: "no stored runs in the window"}},
		},
		{
			name: "marks the whole read unknown when the store refuses it",
			args: []string{"41"}, storeParams: []string{"runs=[(41,0)]"}, storeExit: 2, storeAnswer: []string{run1, job1},
			wantExit: 1, wantRows: []view{{Coverage: "UNKNOWN", Reason: "store query failed"}}, wantError: "exit status 2",
		},
		{
			name: "marks an invalid response unknown without publishing partial output",
			args: []string{"41"}, storeParams: []string{"runs=[(41,0)]"}, storeAnswer: []string{run1, `{"run_id":`},
			wantExit: 1, wantRows: []view{{Coverage: "UNKNOWN", Reason: "invalid store response"}},
		},
		{
			name: "reports a missing store client",
			args: []string{"41"}, omitStore: true,
			wantExit: 1, wantRows: []view{{Coverage: "UNKNOWN", Reason: "store query failed"}}, wantError: "tq",
		},
		{
			name: "rejects a malformed attempt before reading either service",
			args: []string{"41/0"}, omitStore: true,
			wantExit: 2, wantError: "run or attempt",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			t.Setenv("LEGION_GH_PATH", filepath.Join(dir, "gh"))
			ghCalled, storeCalled := filepath.Join(dir, "gh.called"), filepath.Join(dir, "tq.called")
			t.Setenv("CI_HISTORY_GH_CALLED", filepath.Join(dir, "gh.control"))
			writeCIHistoryFixture(t, filepath.Join(dir, "gh"), `printf 'called\n' >> "$CI_HISTORY_GH_CALLED"; exit 92`)
			if err := exec.CommandContext(t.Context(), filepath.Join(dir, "gh")).Run(); err == nil {
				t.Fatal("GitHub control did not fail")
			}
			if got, err := os.ReadFile(filepath.Join(dir, "gh.control")); string(got) != "called\n" || err != nil {
				t.Fatalf("GitHub control marker = %q, %v", got, err)
			}
			t.Setenv("CI_HISTORY_GH_CALLED", ghCalled)
			t.Setenv("CI_HISTORY_TQ_CALLED", storeCalled)
			t.Setenv("CI_HISTORY_TQ_ANSWER", strings.Join(tc.storeAnswer, "\n"))
			t.Setenv("CI_HISTORY_TQ_EXIT", strconv.Itoa(tc.storeExit))
			if !tc.omitStore {
				script := `printf 'called\n' >> "$CI_HISTORY_TQ_CALLED"` + "\n"
				for _, param := range append([]string{"repo=sample/ci"}, tc.storeParams...) {
					script += `case "|$*|" in *" ` + param + ` "*|*" ` + param + `|"*) ;; *) exit 93 ;; esac` + "\n"
				}
				script += `test "$1 $2 $3" = 'sql --format JSONEachRow' || exit 94` + "\n" + `printf '%s\n' "$CI_HISTORY_TQ_ANSWER"; exit "$CI_HISTORY_TQ_EXIT"`
				writeCIHistoryFixture(t, filepath.Join(dir, "tq"), script)
			}
			var out, stderr bytes.Buffer
			args := append([]string{"legion", "ci-history", "SAMPLE/CI"}, tc.args...)
			if code := run(t.Context(), args, &out, &stderr); code != tc.wantExit || !strings.Contains(stderr.String(), tc.wantError) {
				t.Errorf("exit = %d, want %d, stderr = %q (want %q), stdout = %q", code, tc.wantExit, stderr.String(), tc.wantError, out.String())
			}
			var got []view
			for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
				if line == "" {
					continue
				}
				var row view
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatalf("invalid history row %q: %v", line, err)
				}
				got = append(got, row)
			}
			if !slices.Equal(got, tc.wantRows) || !strings.Contains(out.String(), tc.wantOutput) {
				t.Errorf("rows = %+v, want %+v; stdout = %s", got, tc.wantRows, out.String())
			}
			if got, err := os.ReadFile(storeCalled); !tc.omitStore && (err != nil || string(got) != "called\n") {
				t.Errorf("store calls = %q, %v; want one", got, err)
			}
			if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
				t.Errorf("GitHub was called or its marker is unreadable: %v", err)
			}
		})
	}
}

func writeCIHistoryFixture(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}
