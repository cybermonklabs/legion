package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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
		{"dispatch-verdict-name", 1, "ci-ok (dispatch)"},
		{"dispatch-private-names", 1, "private-names (dispatch)"},
		{"title-beside-verdict", 1, "pr-title"},
		{"verdict-missing", 1, "missing job ci-ok"},
		{"private-names-failed", 1, "completed with failure"},
		{"required-job-cancelled", 1, "cancelled"},
		{"required-job-failed", 1, "failure"},
		{"required-job-no-conclusion", 3, "completed"},
		{"required-job-queued", 3, "completed"},
		{"run-no-conclusion", 3, "run"},
		{"run-not-completed", 3, "run"},
		{"run-attempt-2", 3, "attempt"},
		{"staging-no-job-has-run", 3, "completed"},
		{"other-sha", 1, "head_sha"},
		{"one-level-ref", 1, "head_branch"},
		{"other-branch", 1, "head_branch"},
		{"wrong-event", 1, "workflow_dispatch"},
		{"other-workflow", 1, ".github/workflows/ci.yaml"},
		{"no-cache-evidence", 3, "bazel-bep-"},
		{"native-cache-unset", 1, "remote cache"},
		{"native-invocations-unreadable", 3, "invocation"},
		{"native-read-disabled", 1, "cache read"},
		{"native-writes-absent", 1, "native writes"},
		{"native-writes-disabled", 1, "native writes"},
		{"one-invocation-without-writes", 1, "bazel-bep-test-x86_64-1"},
		{"bep-other-run", 3, "not this run's"},
		{"bep-other-head", 3, "not this run's"},
		{"re-run-replaces-artifacts", 3, "latest attempt is 2"},
		{"all-legs-empty", 3, "all empty legs"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFixture(t, "staging", tc) })
	}
}

// The merge bot's staging push starts ci.yaml's push run on the bot's branch. This fixture is
// merge-bot-check's own --record of a real such run, 49673787694: a push of this pull request's
// head bcc5aa37 to a bot branch, with its attempt-1 jobs and every test leg's bazel-bep artifact,
// unchanged. That run failed on tests later commits of this pull request fix, so the checker must
// fail it on the run's and ci-ok's conclusions alone: every job name, ref, event and cache artifact
// it requires is one ci.yaml makes on that push. A check that required a job or artifact ci.yaml
// does not make there would add a failure or an UNKNOWN line.
func TestStagingJudgesARecordedPushRunOfCIYAMLByItsConclusionsAlone(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--from-file", filepath.Join("testdata", "staging", "push-recorded-jobs.json")}, &stdout, &stderr)
	want := []string{
		"FAIL: run 49673787694 completed with failure, not success",
		"FAIL: required job ci-ok (153051277099) completed with failure, not success",
	}
	if got := strings.Split(strings.TrimSpace(stderr.String()), "\n"); code != 1 || stdout.Len() != 0 || !slices.Equal(got, want) {
		t.Fatalf("exit=%d stdout=%q stderr lines=%q, want exit 1 and exactly %q", code, &stdout, got, want)
	}
}
