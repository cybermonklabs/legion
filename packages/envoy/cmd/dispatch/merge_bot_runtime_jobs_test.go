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

// The stand-in's jobs carry ci.yaml's own verdict names on a merge-bot staging dispatch: jobs.json
// holds them as ci.yaml names them there, which workflow-expressions.test.sh holds equal to ci.yaml
// and to merge-bot-check's staging verdicts.
func TestRuntimeStagingJobsCarryEachRunsVerdictNames(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "merge-bot-runtime", "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := json.Unmarshal(b, &names); err != nil {
		t.Fatal(err)
	}
	h := &mergeBotRuntime{jobNames: names, githubURL: "https://api.example.test"}
	named := func(run runtimeRun) map[string]bool {
		seen := map[string]bool{}
		for _, raw := range h.jobs(run) {
			seen[raw.(map[string]any)["name"].(string)] = true
		}
		return seen
	}
	staging := named(runtimeRun{ID: 101, Event: "workflow_dispatch", Staging: true})
	for _, name := range []string{"ci-ok (dispatch)", "pr-title (dispatch)", "private-names (dispatch)", "envoy-go / envoy-go (leg 7)"} {
		if !staging[name] {
			t.Errorf("a staging dispatch's jobs lack %q", name)
		}
	}
	for _, name := range []string{"ci-ok", "private-names", "pr-title"} {
		if staging[name] {
			t.Errorf("a staging dispatch's jobs expose required name %q", name)
		}
	}
	other := named(runtimeRun{ID: 102, Event: "workflow_dispatch"})
	if !other["ci-ok (dispatch)"] || !other["pr-title (dispatch)"] || other["private-names (dispatch)"] {
		t.Errorf("another dispatch's job names = %v, want the dispatch verdict and title without private-names", other)
	}
	push := named(runtimeRun{ID: 103, Event: "push"})
	if !push["ci-ok (staging)"] || !push["pr-title (staging)"] || !push["private-names (staging)"] || push["ci-ok (dispatch)"] {
		t.Errorf("a push run's job names = %v, want the (staging) names", push)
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
