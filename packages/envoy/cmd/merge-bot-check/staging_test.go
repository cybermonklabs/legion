package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
		{"plain-verdict-name", 1, "ci-ok"},
		{"plain-private-names", 1, "private-names"},
		{"plain-verdict-beside-staging", 1, "ci-ok"},
		{"plain-title-beside-staging", 1, "pr-title"},
		{"plain-private-names-beside-staging", 1, "private-names"},
		{"private-names-missing", 1, "missing job private-names (dispatch)"},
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
		{"wrong-event", 1, "workflow_dispatch"},
		{"wrong-title", 1, "merge-bot check"},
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

// A merge-bot staging dispatch of ci.yaml carries the job names of ci.yaml's own graph route. This
// fixture is a real graph-route run's attempt-1 jobs (run 49565288052), re-labelled as the staging
// dispatch of its tree: the event, the run name, the staging ref, its verdict jobs under their
// (dispatch) names, and pr-title, which a dispatch skips, as GitHub lists a skipped job; its cache
// artifact is that run's bazel-bep-test-arm64-1, as the artifact listing and its ordinary/bep.json
// gave it. A check that requires a job or artifact ci.yaml does not make fails it.
func TestStagingPassesARecordedDispatchOfCIYAML(t *testing.T) {
	checkFixture(t, "staging", fixtureCase{"dispatch-recorded-jobs", 0, ""})
}
