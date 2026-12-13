package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestRuntimeRepositoryHasPrivateNamesPolicy(t *testing.T) {
	if !slices.Contains(mergewindow.RepositoryRequiredChecks(runtimeRepo), mergebot.PrivateNamesCheck) {
		t.Fatalf("runtime repository %q does not require private-names", runtimeRepo)
	}
	if slices.Contains(mergewindow.RepositoryRequiredChecks("acme/widgets"), mergebot.PrivateNamesCheck) {
		t.Fatal("another repository unexpectedly requires private-names")
	}
}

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

func TestRuntimeFailureArtifactCarriesEmptyGlobalDirs(t *testing.T) {
	h := &mergeBotRuntime{scenario: runtimeScenario{Failure: "one"}}
	_, name, data := h.artifact(runtimeRun{ID: 101, Push: 1})
	if name != "bazel-failed-10104" {
		t.Fatalf("artifact name = %q", name)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) != 1 {
		t.Fatalf("artifact archive = %+v, %v", archive, err)
	}
	reader, err := archive.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		GlobalDirs []string `json:"global_dirs"`
	}
	decodeErr := json.NewDecoder(reader).Decode(&file)
	closeErr := reader.Close()
	if decodeErr != nil || closeErr != nil || file.GlobalDirs == nil || len(file.GlobalDirs) != 0 {
		t.Fatalf("global_dirs = %v, decode=%v close=%v; want []", file.GlobalDirs, decodeErr, closeErr)
	}
}

func TestRuntimeGitHubReportsBothStackLayers(t *testing.T) {
	h := &mergeBotRuntime{
		scenario: runtimeScenario{Stacked: true},
		visible:  2,
		pulls: []runtimePull{
			{Number: 1, Head: "lower", BaseRef: "main"},
			{Number: 2, Head: "upper", BaseRef: "feature-1"},
		},
	}
	type stack struct {
		Number  int    `json:"number"`
		BaseRef string `json:"baseRefName"`
	}
	type pull struct {
		Number int    `json:"number"`
		Stack  *stack `json:"stack"`
	}
	type response struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					Nodes []pull `json:"nodes"`
				} `json:"pullRequests"`
				P0 pull `json:"p0"`
			} `json:"repository"`
		} `json:"data"`
	}
	var answer response
	check := func(query string, dst *pull) {
		t.Helper()
		status, data := h.graphQL([]byte(query))
		if status != 200 || json.Unmarshal(data, &answer) != nil {
			t.Fatalf("GraphQL status=%d body=%s", status, data)
		}
		if dst.Stack == nil || dst.Stack.Number != 1 || dst.Stack.BaseRef != "main" {
			t.Fatalf("pull #%d stack = %+v, want stack 1 based on main", dst.Number, dst.Stack)
		}
	}
	status, data := h.graphQL([]byte(`{"query":"pullRequests(states:OPEN"}`))
	if status != 200 || json.Unmarshal(data, &answer) != nil || len(answer.Data.Repository.PullRequests.Nodes) != 2 {
		t.Fatalf("open pull response status=%d body=%s", status, data)
	}
	for _, p := range answer.Data.Repository.PullRequests.Nodes {
		if p.Stack == nil || p.Stack.Number != 1 || p.Stack.BaseRef != "main" {
			t.Fatalf("pull #%d stack = %+v, want stack 1 based on main", p.Number, p.Stack)
		}
	}
	check(`{"query":"p0:pullRequest(number:$n0)","variables":{"n0":2}}`, &answer.Data.Repository.P0)
	h.scenario.Stacked = false
	status, data = h.graphQL([]byte(`{"query":"pullRequests(states:OPEN"}`))
	answer = response{}
	if status != 200 || json.Unmarshal(data, &answer) != nil || len(answer.Data.Repository.PullRequests.Nodes) != 2 {
		t.Fatalf("unstacked response status=%d body=%s", status, data)
	}
	for _, p := range answer.Data.Repository.PullRequests.Nodes {
		if p.Stack != nil {
			t.Fatalf("unstacked pull #%d has stack %+v", p.Number, p.Stack)
		}
	}
}
