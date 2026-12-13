package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeStagingJobsMatchGraphCI(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "merge-bot-runtime", "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := json.Unmarshal(b, &names); err != nil {
		t.Fatal(err)
	}
	h := &mergeBotRuntime{jobNames: names, githubURL: "https://api.example.test"}
	jobs := h.jobs(runtimeRun{ID: 101, Event: "push"})
	seen := map[string]bool{}
	for _, raw := range jobs {
		job := raw.(map[string]any)
		seen[job["name"].(string)] = true
	}
	for _, name := range []string{"targets", "pr-title (staging)", "test-arm64 (1)", "test-x86_64 (2)", "test-browser (1)", "private-names (staging)", "ci-ok (staging)", "envoy-go-legs / envoy-go (leg 5)", "envoy-go-race-docs / envoy-go-race-docs (leg 3)"} {
		if !seen[name] {
			t.Errorf("staging jobs lack %q", name)
		}
	}
	for _, name := range []string{"ci-ok", "private-names", "pr-title"} {
		if seen[name] {
			t.Errorf("staging jobs expose required name %q", name)
		}
	}
	dispatch := h.jobs(runtimeRun{ID: 102, Event: "workflow_dispatch"})
	seen = map[string]bool{}
	for _, raw := range dispatch {
		job := raw.(map[string]any)
		seen[job["name"].(string)] = true
	}
	if !seen["ci-ok (dispatch)"] || !seen["pr-title (dispatch)"] || seen["private-names (staging)"] {
		t.Errorf("dispatch job names = %v, want dispatch verdict and title without private-names", seen)
	}
}
