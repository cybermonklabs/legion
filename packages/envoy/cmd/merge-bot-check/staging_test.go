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
		{"missing-leg", 1, "test-x86_64 (2)"},
		{"missing-native-leg", 1, "envoy-go-race-docs"},
		{"missing-envoy-go-leg", 1, "envoy-go (leg 7)"},
		{"extra-leg", 1, "test-browser (3)"},
		{"plain-verdict-name", 1, "ci-ok"},
		{"private-names-missing", 1, "private-names"},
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
		{"wrong-event", 1, "push"},
		{"run-attempt-2", 3, "attempt"},
		{"plain-title-name", 1, "pr-title"},
		{"plain-private-names", 1, "private-names"},
		{"plain-verdict-beside-staging", 1, "ci-ok"},
		{"plain-private-names-beside-staging", 1, "private-names"},
		{"plain-title-beside-staging", 1, "pr-title"},
		{"bep-replaced-by-attempt-2-synthetic", 3, "test-x86_64"},
		{"bep-other-job", 3, "test-x86_64"},
		{"bep-other-check-run", 3, "test-x86_64"},
		{"bep-other-run", 3, "test-x86_64"},
		{"bep-other-leg", 3, "test-x86_64"},
		{"bep-other-head", 3, "test-x86_64"},
		{"missing-leg-labels", 3, "labels"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFixture(t, "staging", tc) })
	}
}
