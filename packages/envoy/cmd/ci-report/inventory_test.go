package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type inventoryStep struct {
	ID   string            `yaml:"id"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

type inventoryWorkflow struct {
	On   yaml.Node `yaml:"on"`
	Jobs map[string]struct {
		Uses  string          `yaml:"uses"`
		Steps []inventoryStep `yaml:"steps"`
	} `yaml:"jobs"`
}

type inventoryAction struct {
	Runs struct {
		Steps []inventoryStep `yaml:"steps"`
	} `yaml:"runs"`
}

func readInventoryYAML(t *testing.T, root, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

//ci:reads bazel/bazel-select.sh TestEveryBazelTestInvocationReportsTargets runs the selector's execution inventory
//ci:reads bazel/bazel_patterns.py TestEveryBazelTestInvocationReportsTargets runs the selector's workflow parser
//ci:reads .github/scripts/ci_router_outputs.py TestEveryBazelTestInvocationReportsTargets imports the selector's workflow expression evaluator
//ci:reads .github/scripts/ci_ok_classes.py TestEveryBazelTestInvocationReportsTargets imports the evaluator's CI class reader
//ci:reads .github/scripts/ci-ok-classes.jq TestEveryBazelTestInvocationReportsTargets declares the class reader's data
//ci:reads .github/workflows/** TestEveryBazelTestInvocationReportsTargets reads every workflow's invocations and entry events
//ci:reads .github/actions/bazel-test/action.yml TestEveryBazelTestInvocationReportsTargets reads the shared target-report adapter
//ci:reads .github/actions/dispatch-results/action.yml TestEveryBazelTestInvocationReportsTargets executes the report planner's event admission

func (workflow inventoryWorkflow) events() []string {
	switch workflow.On.Kind {
	case yaml.ScalarNode:
		return []string{workflow.On.Value}
	case yaml.SequenceNode:
		events := make([]string, 0, len(workflow.On.Content))
		for _, event := range workflow.On.Content {
			events = append(events, event.Value)
		}
		return events
	case yaml.MappingNode:
		events := make([]string, 0, len(workflow.On.Content)/2)
		for index := 0; index < len(workflow.On.Content); index += 2 {
			events = append(events, workflow.On.Content[index].Value)
		}
		return events
	default:
		return nil
	}
}

func TestEveryBazelTestInvocationReportsTargets(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", "bazel/bazel-select.sh", "units")
	command.Dir = root
	output, err := command.Output()
	if err != nil {
		t.Fatalf("selector execution inventory: %v", err)
	}
	var units map[string]map[string]struct {
		Legs int `json:"legs"`
		Runs []struct {
			Workflow string `json:"workflow"`
			Job      string `json:"job"`
			Steps    []struct {
				Command string `json:"command"`
			} `json:"steps"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(output, &units); err != nil {
		t.Fatal(err)
	}
	var adapter inventoryAction
	readInventoryYAML(t, root, ".github/actions/bazel-test/action.yml", &adapter)
	commonReports := false
	for _, step := range adapter.Runs.Steps {
		if step.Uses == "./.github/actions/dispatch-results" && step.With["unit"] == "${{ inputs.unit }}" &&
			step.With["bazel-results"] == "${{ runner.temp }}/bazel-test/${{ inputs.job }}-${{ inputs.unit }}-${{ inputs.leg }}" {
			commonReports = true
		}
	}
	workflows := map[string]inventoryWorkflow{}
	entries, err := os.ReadDir(filepath.Join(root, ".github/workflows"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") && !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}
		path := ".github/workflows/" + entry.Name()
		var workflow inventoryWorkflow
		readInventoryYAML(t, root, path, &workflow)
		workflows[path] = workflow
	}
	var action inventoryAction
	readInventoryYAML(t, root, ".github/actions/dispatch-results/action.yml", &action)
	var plan string
	for _, step := range action.Runs.Steps {
		if step.ID == "plan" {
			plan = step.Run
		}
	}
	if plan == "" {
		t.Fatal("the report action has no planner")
	}
	checked := map[string]bool{}
	assertProducer := func(entry, event string, admitted bool) {
		t.Helper()
		key := entry + ":" + event
		if checked[key] {
			return
		}
		checked[key] = true
		workflow := "cybermonklabs/legion/" + entry + "@refs/heads/main"
		command := exec.Command("bash", "-c", plan)
		command.Dir = root
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
			"REPORT=", "OUTCOMES=", "BAZEL_RESULTS=not-readable", "BAZEL_SELECTION=", "UNIT=checks", "CONFIG=",
			"GITHUB_REPOSITORY=cybermonklabs/legion", "GITHUB_EVENT_NAME=" + event, "GITHUB_WORKFLOW_REF=" + workflow}
		output, err := command.CombinedOutput()
		if admitted {
			if err == nil || !strings.Contains(string(output), "::error") || strings.Contains(string(output), "::notice") {
				t.Errorf("%s should reach report validation, not be silently unsent: %v %s", key, err, output)
			}
		} else if err != nil || !strings.Contains(string(output), "event="+event) || !strings.Contains(string(output), "workflow="+workflow) {
			t.Errorf("%s should send nothing and name its entry/event: %v %s", key, err, output)
		}
	}
	// Keep entry/event distinctions: a reusable browser/docs invocation is reported
	// through CI, but its own scheduled/push/manual entry remains explicitly unsent.
	reachable := func(entry, destination string) bool {
		seen := map[string]bool{}
		pending := []string{entry}
		for len(pending) > 0 {
			path := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if path == destination {
				return true
			}
			if seen[path] {
				continue
			}
			seen[path] = true
			for _, job := range workflows[path].Jobs {
				if strings.HasPrefix(job.Uses, "./.github/workflows/") {
					pending = append(pending, strings.TrimPrefix(job.Uses, "./"))
				}
			}
		}
		return false
	}
	producerEvents := func(path string) []string {
		var answer []string
		for entry, workflow := range workflows {
			if !reachable(entry, path) {
				continue
			}
			for _, event := range workflow.events() {
				if event == "workflow_call" {
					continue
				}
				sent := entry == ".github/workflows/ci.yaml" && (event == "pull_request" || event == "merge_group" || event == "schedule") ||
					entry == ".github/workflows/large-pr-lanes.yaml" && event == "pull_request_review"
				assertProducer(entry, event, sent)
				disposition := "not-sent"
				if sent {
					disposition = "reported"
				}
				answer = append(answer, fmt.Sprintf("%s:%s=%s", entry, event, disposition))
			}
		}
		return answer
	}
	invocations := 0
	for job, own := range units {
		for unit, modeled := range own {
			for _, run := range modeled.Runs {
				for _, step := range run.Steps {
					if step.Command != "test" {
						continue
					}
					invocations++
					if !commonReports {
						t.Errorf("%s/%s (%s job %s, %d legs) has no target report associated with its captured invocation", job, unit, run.Workflow, run.Job, modeled.Legs)
					}
					t.Logf("common %s/%s (%s:%s; %d legs): %v", job, unit, run.Workflow, run.Job, modeled.Legs, producerEvents(run.Workflow))
				}
			}
		}
	}
	direct := 0
	rawTest := regexp.MustCompile(`(?:^|[[:space:];|&])(?:bazel|bazelisk)[[:space:]]+test(?:[[:space:]]|$)`)
	for path, workflow := range workflows {
		for job, body := range workflow.Jobs {
			for index, step := range body.Steps {
				tests := step.With["command"] == "" || step.With["command"] == "test"
				if step.Uses == "./.github/actions/bazel-test" && tests && step.With["list-only"] != "true" && strings.TrimSpace(step.With["dispatch-results"]) == "" {
					t.Errorf("%s:%s step %d (%s/%s) passes no dispatch-results configuration", path, job, index+1, step.With["job"], step.With["unit"])
				}
			}
			for _, step := range body.Steps {
				if rawTest.MatchString(step.Run) {
					t.Errorf("%s:%s has an unreported direct Bazel test invocation (step %q)", path, job, step.ID)
				}
				if !strings.Contains(step.Run, ".github/scripts/bazel-test-direct.sh ") {
					continue
				}
				direct++
				if step.ID == "" {
					t.Errorf("%s:%s direct invocation has no identity for its report", path, job)
					continue
				}
				matches := 0
				for _, report := range body.Steps {
					if report.Uses == "./.github/actions/dispatch-results" && report.With["bazel-results"] == "${{ steps."+step.ID+".outputs.results }}" && report.With["unit"] != "" {
						matches++
					}
				}
				if matches != 1 {
					t.Errorf("%s:%s direct invocation %s has %d associated reports, want one", path, job, step.ID, matches)
				}
				t.Logf("direct %s:%s:%s: %v", path, job, step.ID, producerEvents(path))
			}
		}
	}
	if invocations == 0 || direct == 0 {
		t.Fatalf("incomplete inventory: %d common invocations and %d direct invocations", invocations, direct)
	}
	t.Logf("inventory retained %d common execution shapes and %d direct invocations", invocations, direct)
}

//ci:reads .github/actions/dispatch-results/action.yml TestUnadmittedTargetProducersSendNothingAndNameTheirIdentity executes the report planner
func TestUnadmittedTargetProducersSendNothingAndNameTheirIdentity(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	var action inventoryAction
	readInventoryYAML(t, root, ".github/actions/dispatch-results/action.yml", &action)
	plan := ""
	for _, step := range action.Runs.Steps {
		if step.ID == "plan" {
			plan = step.Run
		}
	}
	if plan == "" {
		t.Fatal("the action has no planning step")
	}
	for _, row := range []struct{ event, entry string }{
		{"push", ".github/workflows/docs-pages.yaml"}, {"workflow_dispatch", ".github/workflows/ci.yaml"},
		{"schedule", ".github/workflows/dispatch-browser-nightly.yaml"}, {"workflow_dispatch", ".github/workflows/dispatch-browser-nightly.yaml"},
	} {
		t.Run(row.event+":"+row.entry, func(t *testing.T) {
			workflow := "cybermonklabs/legion/" + row.entry + "@refs/heads/main"
			command := exec.Command("bash", "-c", plan)
			command.Dir = root
			command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "REPORT=", "OUTCOMES=", "BAZEL_RESULTS=not-readable", "BAZEL_SELECTION=", "UNIT=checks", "CONFIG=",
				"GITHUB_REPOSITORY=cybermonklabs/legion", "GITHUB_EVENT_NAME=" + row.event, "GITHUB_WORKFLOW_REF=" + workflow}
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("unadmitted producer failed instead of making no report: %v %s", err, output)
			}
			if !strings.Contains(string(output), "event="+row.event) || !strings.Contains(string(output), "workflow="+workflow) {
				t.Fatalf("the not-sent observation omits event/workflow: %s", output)
			}
		})
	}
}
