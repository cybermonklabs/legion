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
		{"plain-title-name", 1, "pr-title"},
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
		{"one-invocation-without-writes", 1, "bazel-bep-test-test-1"},
		{"bep-other-run", 3, "identity"},
		{"bep-other-head", 3, "identity"},
		{"bep-without-attempt", 3, "identity"},
		{"bep-replaced-by-attempt-2-synthetic", 3, "identity"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFixture(t, "staging", tc) })
	}
}

// A merge-bot staging dispatch of ci.yaml carries the job names of ci.yaml's own graph. This
// fixture is a real ci.yaml run's attempt-1 jobs (run 49531819764), re-labelled as the staging
// dispatch of its tree: the event, the run name, the staging ref, and the three verdict jobs under
// their (dispatch) names; its cache artifact is that run's bazel-bep-envoy-go-skips-1 evidence. A
// check that requires a job or artifact ci.yaml does not make fails it.
func TestStagingPassesARecordedDispatchOfCIYAML(t *testing.T) {
	checkFixture(t, "staging", fixtureCase{"dispatch-recorded-jobs", 0, ""})
}
