package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagingFromFile(t *testing.T) {
	base, err := os.ReadFile(filepath.Join("testdata", "staging", "synthetic-pass.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		code   int
		fault  string
		change func(map[string]any)
	}{
		{"synthetic-pass", 0, "", nil},
		{"other-sha", 1, "head_sha", func(r map[string]any) { r["expected_sha"] = strings.Repeat("b", 40) }},
		{"one-level-ref", 1, "head_branch", func(r map[string]any) {
			stagingObject(r, "run")["head_branch"] = "automation/merge-bot/019b0234-1234-7000-8000-000000000001"
		}},
		{"wrong-event", 1, "push", func(r map[string]any) { stagingObject(r, "run")["event"] = "pull_request" }},
		{"run-attempt-2", 3, "attempt", func(r map[string]any) { stagingObject(r, "run")["run_attempt"] = 2 }},
		{"missing-leg", 1, "test-x86_64 (2)", func(r map[string]any) { removeStagingJob(r, "test-x86_64 (2)") }},
		{"missing-native-leg", 1, "envoy-go-race-docs / envoy-go-race-docs (leg 1)", func(r map[string]any) { removeStagingJob(r, "envoy-go-race-docs / envoy-go-race-docs (leg 1)") }},
		{"extra-leg", 1, "test-browser (3)", func(r map[string]any) {
			r["jobs"] = append(r["jobs"].([]any), map[string]any{"id": 20, "name": "test-browser (3)", "status": "completed", "conclusion": "success"})
		}},
		{"plain-verdict-name", 1, "ci-ok", func(r map[string]any) { stagingJob(r, "ci-ok (staging)")["name"] = "ci-ok" }},
		{"plain-title-name", 1, "pr-title", func(r map[string]any) { stagingJob(r, "pr-title (staging)")["name"] = "pr-title" }},
		{"plain-private-names", 1, "private-names", func(r map[string]any) { stagingJob(r, "private-names (staging)")["name"] = "private-names" }},
		{"plain-verdict-beside-staging", 1, "ci-ok", func(r map[string]any) {
			r["jobs"] = append(r["jobs"].([]any), map[string]any{"id": 21, "name": "ci-ok", "status": "completed", "conclusion": "success"})
		}},
		{"plain-private-names-beside-staging", 1, "private-names", func(r map[string]any) {
			r["jobs"] = append(r["jobs"].([]any), map[string]any{"id": 22, "name": "private-names", "status": "completed", "conclusion": "success"})
		}},
		{"plain-title-beside-staging", 1, "pr-title", func(r map[string]any) {
			r["jobs"] = append(r["jobs"].([]any), map[string]any{"id": 23, "name": "pr-title", "status": "completed", "conclusion": "success"})
		}},
		{"private-names-missing", 1, "private-names", func(r map[string]any) { removeStagingJob(r, "private-names (staging)") }},
		{"required-job-failed", 1, "failure", func(r map[string]any) { stagingJob(r, "test-x86_64 (2)")["conclusion"] = "failure" }},
		{"required-job-queued", 3, "test-x86_64 (2)", func(r map[string]any) {
			j := stagingJob(r, "test-x86_64 (2)")
			j["status"] = "queued"
			j["conclusion"] = ""
		}},
		{"required-job-cancelled", 1, "cancelled", func(r map[string]any) { stagingJob(r, "test-x86_64 (2)")["conclusion"] = "cancelled" }},
		{"required-job-no-conclusion", 3, "test-x86_64 (2)", func(r map[string]any) { stagingJob(r, "test-x86_64 (2)")["conclusion"] = "" }},
		{"run-not-completed", 3, "run", func(r map[string]any) {
			j := stagingObject(r, "run")
			j["status"] = "in_progress"
			j["conclusion"] = ""
		}},
		{"run-no-conclusion", 3, "run", func(r map[string]any) { stagingObject(r, "run")["conclusion"] = "" }},
		{"selection-of-attempt-2", 3, "2", func(r map[string]any) { stagingObject(r, "selection")["run_attempt"] = "2" }},
		{"selection-other-head", 1, "head", func(r map[string]any) { stagingObject(r, "selection")["head_sha"] = strings.Repeat("b", 40) }},
		{"selection-incomplete", 3, "selection", func(r map[string]any) { stagingObject(r, "selection")["complete"] = false }},
		{"selection-route-pull-request", 1, "route", func(r map[string]any) { stagingObject(r, "selection")["route"] = "pull_request" }},
		{"bep-replaced-by-attempt-2-synthetic", 3, "test-x86_64", func(r map[string]any) {
			stagingObject(stagingObject(r, "leg_attempts"), "test-x86_64-2")["run_attempt"] = "2"
		}},
		{"bep-without-attempt", 3, "test-x86_64", func(r map[string]any) { delete(stagingObject(r, "leg_attempts"), "test-x86_64-2") }},
		{"bep-other-job", 3, "test-x86_64", func(r map[string]any) {
			stagingObject(stagingObject(r, "leg_attempts"), "test-x86_64-2")["job"] = "test-arm64"
		}},
		{"bep-other-check-run", 3, "test-x86_64", func(r map[string]any) {
			stagingObject(stagingObject(r, "leg_attempts"), "test-x86_64-2")["check_run_id"] = "999"
		}},
		{"bep-other-run", 3, "test-x86_64", func(r map[string]any) {
			stagingObject(stagingObject(r, "leg_attempts"), "test-x86_64-2")["run_id"] = "102"
		}},
		{"bep-other-leg", 3, "test-x86_64", func(r map[string]any) { stagingObject(stagingObject(r, "leg_attempts"), "test-x86_64-2")["leg"] = "1" }},
		{"bep-other-head", 3, "test-x86_64", func(r map[string]any) {
			stagingObject(stagingObject(r, "leg_attempts"), "test-x86_64-2")["head_sha"] = strings.Repeat("b", 40)
		}},
		{"missing-leg-labels", 3, "labels", func(r map[string]any) {
			delete(stagingObject(stagingObject(stagingObject(stagingObject(r, "selection"), "legs"), "test-arm64"), "1"), "labels")
		}},
		{"no-cache-read", 1, "cache read", func(r map[string]any) { stagingObject(r, "job_logs")["17"] = "cache unavailable" }},
		{"native-writes-disabled", 1, "native writes", func(r map[string]any) { stagingOptions(r)["remote_upload_local_results"] = "false" }},
		{"native-writes-absent", 1, "native writes", func(r map[string]any) { delete(stagingOptions(r), "remote_upload_local_results") }},
		{"native-read-disabled", 1, "cache read", func(r map[string]any) { stagingOptions(r)["remote_accept_cached"] = "false" }},
		{"native-cache-unset", 1, "remote cache", func(r map[string]any) { delete(stagingOptions(r), "remote_cache") }},
		{"one-invocation-without-writes", 1, "native writes", func(r map[string]any) {
			inv := stagingObject(r, "job_invocations")
			inv["17"] = append(inv["17"].([]any), map[string]any{"id": "second", "command": "test", "options": map[string]any{"remote_cache": "grpc://127.0.0.1:19092", "remote_upload_local_results": "false"}})
		}},
		{"native-logs-unreadable", 3, "log", func(r map[string]any) { delete(stagingObject(r, "job_logs"), "17") }},
		{"native-invocations-unreadable", 3, "invocation", func(r map[string]any) { delete(stagingObject(r, "job_invocations"), "17") }},
		{"empty", 3, "jobs", func(r map[string]any) { r["jobs"] = []any{} }},
		{"staging-no-job-has-run", 3, "completed", func(r map[string]any) {
			for _, raw := range r["jobs"].([]any) {
				j := raw.(map[string]any)
				j["status"] = "queued"
				j["conclusion"] = ""
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var record map[string]any
			if err := json.Unmarshal(base, &record); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(record)
			}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), tc.name+".json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--from-file", path}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if code != tc.code || (tc.fault != "" && !strings.Contains(text, tc.fault)) {
				t.Fatalf("exit=%d, want %d containing %q: %s", code, tc.code, tc.fault, text)
			}
			if (code == 0) != strings.Contains(text, "PASS") {
				t.Fatalf("incorrect PASS output: %s", text)
			}
		})
	}
}

func stagingObject(r map[string]any, key string) map[string]any { return r[key].(map[string]any) }

func stagingJob(r map[string]any, name string) map[string]any {
	for _, raw := range r["jobs"].([]any) {
		j := raw.(map[string]any)
		if j["name"] == name {
			return j
		}
	}
	panic("fixture has no job " + name)
}

func removeStagingJob(r map[string]any, name string) {
	jobs := r["jobs"].([]any)
	for i, raw := range jobs {
		if raw.(map[string]any)["name"] == name {
			r["jobs"] = append(jobs[:i], jobs[i+1:]...)
			return
		}
	}
	panic("fixture has no job " + name)
}

func stagingOptions(r map[string]any) map[string]any {
	inv := stagingObject(r, "job_invocations")["17"].([]any)[0].(map[string]any)
	return stagingObject(inv, "options")
}

func TestStagingRecordedDrill(t *testing.T) {
	for _, tc := range []fixtureCase{
		{"drill-pass", 0, ""},
		{"bep-replaced-by-attempt-2", 3, "attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("testdata", "staging", tc.name+".json")
			if _, err := os.Stat(path); os.IsNotExist(err) {
				t.Skip("waiting for task 7's real staging drill record")
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var origin struct {
				Synthetic bool `json:"synthetic"`
			}
			if err := json.Unmarshal(data, &origin); err != nil {
				t.Fatal(err)
			}
			if origin.Synthetic {
				t.Fatal("recorded drill fixture is synthetic")
			}
			checkFixture(t, "staging", tc)
		})
	}
}

func TestStagingNamedFixtures(t *testing.T) {
	for _, tc := range []fixtureCase{
		{"synthetic-pass", 0, ""},
		{"empty", 3, "jobs"},
		{"missing-job", 1, "test-x86_64 (2)"},
		{"missing-leg", 1, "test-x86_64 (2)"},
		{"missing-native-leg", 1, "envoy-go-race-docs"},
		{"extra-leg", 1, "test-browser (3)"},
		{"plain-verdict-name", 1, "ci-ok"},
		{"private-names-missing", 1, "private-names"},
		{"native-cache-pass", 0, ""},
		{"native-cache-unset", 1, "remote cache"},
		{"native-invocations-unreadable", 3, "invocation"},
		{"native-logs-unreadable", 3, "log"},
		{"native-read-disabled", 1, "cache read"},
		{"native-writes-absent", 1, "native writes"},
		{"native-writes-disabled", 1, "native writes"},
		{"no-cache-read", 1, "cache read"},
		{"one-invocation-without-writes", 1, "native writes"},
		{"one-level-ref", 1, "head_branch"},
		{"other-sha", 1, "head_sha"},
		{"required-job-cancelled", 1, "cancelled"},
		{"required-job-failed", 1, "failure"},
		{"required-job-no-conclusion", 3, "completed"},
		{"required-job-queued", 3, "completed"},
		{"run-no-conclusion", 3, "run"},
		{"run-not-completed", 3, "run"},
		{"staging-no-job-has-run", 3, "completed"},
		{"selection-of-attempt-2", 3, "attempt"},
		{"selection-other-head", 1, "head"},
		{"selection-incomplete", 3, "selection"},
		{"selection-route-pull-request", 1, "route"},
		{"bep-without-attempt", 3, "attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFixture(t, "staging", tc) })
	}
}
