package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type inventoryStep struct {
	ID              string            `yaml:"id"`
	Name            string            `yaml:"name"`
	If              string            `yaml:"if"`
	Uses            string            `yaml:"uses"`
	Run             string            `yaml:"run"`
	With            map[string]string `yaml:"with"`
	Env             map[string]string `yaml:"env"`
	ContinueOnError string            `yaml:"continue-on-error"`
	TimeoutMinutes  string            `yaml:"timeout-minutes"`
}

type inventoryWorkflow struct {
	On   yaml.Node `yaml:"on"`
	Jobs map[string]struct {
		Uses  string          `yaml:"uses"`
		Steps []inventoryStep `yaml:"steps"`
	} `yaml:"jobs"`
}

type inventoryAction struct {
	Outputs map[string]struct {
		Value string `yaml:"value"`
	} `yaml:"outputs"`
	Runs struct {
		Steps []inventoryStep `yaml:"steps"`
	} `yaml:"runs"`
}

// The report action every Bazel test invocation is reported through, the common action that runs
// a unit's leg, and the script of a direct invocation.
const (
	reportAction  = "./.github/actions/dispatch-results"
	commonAction  = "./.github/actions/bazel-test"
	directCapture = ".github/scripts/bazel-test-direct.sh"
)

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
//ci:reads .github/workflows/** TestEveryBazelTestInvocationReportsTargets reads every workflow's invocations, their report steps and entry events
//ci:reads .github/actions/bazel-test/action.yml TestEveryBazelTestInvocationReportsTargets reads the common action's steps and its invoked and results outputs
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

// TestEveryBazelTestInvocationReportsTargets is the producer census. Each execution the
// selector's model holds (`bazel-select.sh units`: each test step of a workflow job that runs a
// unit) is a step of the common action, and each direct call of bazel-test-direct.sh is an
// invocation of a unit of its job; each such producer has an id, and exactly one step of its
// job reports that producer's results output with its unit and the job's DISPATCH_RESULTS
// configuration. That directory is the producer's own capture, so the report's Bazel
// configuration is the producer's own (configs.json). The report runs after the producer, in a
// step of its own: `!cancelled()` and the producer's `invoked`, so a failed test still reports
// and a skipped producer reports nothing, `continue-on-error`, and a whole-step timeout-minutes
// that STEP_TIMEOUT_MINUTES repeats for the reporter's total deadline. Producers that never both
// run, each pair's if: contradicting on one expression, may share one report: its if: covers
// each one's `invoked`, and its bazel-results (guardedResults) fails by name where two of them
// produced results, so none is dropped in silence. A build or list-only step runs no test, and no
// report reads it. Each producer's entry workflows and events are run through the report
// action's real planner, which sends from ci.yaml and large-pr-lanes.yaml alone.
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
	// The common action reports nothing itself, which would send each invocation a second time
	// beside its job's report step: it hands the job the leg's start and captured directory.
	var adapter inventoryAction
	readInventoryYAML(t, root, ".github/actions/bazel-test/action.yml", &adapter)
	for _, step := range adapter.Runs.Steps {
		if step.Uses == reportAction {
			t.Errorf("the common Bazel action reports in its step %q, so its job's report step would report each invocation again", step.Name)
		}
	}
	if adapter.Outputs["invoked"].Value != "${{ steps.run.outputs.invoked }}" || adapter.Outputs["results"].Value != "${{ steps.run.outputs.results }}" {
		t.Errorf("the common Bazel action hands its job no invoked and results of its run step: %+v", adapter.Outputs)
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
			"REPORT=", "OUTCOMES=", "BAZEL_RESULTS=not-readable", "BAZEL_SELECTION=", "UNIT=checks", "CONFIG=", "STEP_TIMEOUT_MINUTES=5",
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
	// The model's executions: for each workflow job and unit, how many of its steps run a test.
	modeled := map[string]int{}
	for job, own := range units {
		for unit, model := range own {
			for _, run := range model.Runs {
				tests := 0
				for _, step := range run.Steps {
					if step.Command == "test" {
						tests++
					}
				}
				key := run.Workflow + ":" + run.Job + ":" + unit
				if tests > 0 && modeled[key] == 0 {
					t.Logf("modeled %s/%s (%s job %s; %d legs): %d test step(s)", job, unit, run.Workflow, run.Job, model.Legs, tests)
				}
				modeled[key] = max(modeled[key], tests)
			}
		}
	}
	census := map[string]int{}
	common, direct := 0, 0
	rawTest := regexp.MustCompile(`(?:^|[[:space:];|&])(?:bazel|bazelisk)[[:space:]]+test(?:[[:space:]]|$)`)
	for path, workflow := range workflows {
		for job, body := range workflow.Jobs {
			type producer struct {
				index      int
				unit, kind string
			}
			producers := map[string]producer{}
			untested := map[string]bool{}
			for index, step := range body.Steps {
				if rawTest.MatchString(step.Run) {
					t.Errorf("%s:%s has an unreported direct Bazel test invocation (step %q)", path, job, step.ID)
				}
				var unit, kind string
				switch {
				case step.Uses == commonAction:
					if command := step.With["command"]; command != "" && command != "test" || step.With["list-only"] == "true" {
						if step.ID != "" {
							untested[step.ID] = true
						}
						continue
					}
					unit, kind = step.With["unit"], "common"
					census[path+":"+job+":"+unit]++
					common++
				case strings.Contains(step.Run, directCapture+" "):
					words := strings.Fields(step.Run[strings.Index(step.Run, directCapture)+len(directCapture):])
					if len(words) < 3 {
						t.Errorf("%s:%s step %d calls %s with no job, unit and invocation", path, job, index+1, directCapture)
						continue
					}
					unit, kind = strings.Trim(words[1], `"'`), "direct"
					direct++
					if modeled[path+":"+job+":"+unit] == 0 {
						t.Errorf("%s:%s direct invocation %q runs unit %q, of which the selector's model gives this job no test step", path, job, step.ID, unit)
					}
				default:
					continue
				}
				if step.ID == "" {
					t.Errorf("%s:%s %s invocation of unit %s (step %d) has no id, so no report can read its results", path, job, kind, unit, index+1)
					continue
				}
				producers[step.ID] = producer{index: index, unit: unit, kind: kind}
			}
			// Each report step's members: the producers whose results output it reads, in the order
			// its bazel-results first names them.
			members := map[int][]string{}
			for at, report := range body.Steps {
				if report.Uses != reportAction || report.With["bazel-results"] == "" {
					continue
				}
				for _, read := range readsResults.FindAllStringSubmatch(report.With["bazel-results"], -1) {
					if !slices.Contains(members[at], read[1]) {
						members[at] = append(members[at], read[1])
					}
				}
				for _, member := range members[at] {
					if untested[member] {
						t.Errorf("%s:%s report %q reads %s, a build or list-only step that runs no test", path, job, report.Name, member)
					} else if _, known := producers[member]; !known {
						t.Errorf("%s:%s report %q reads %s, which is no test invocation of this job", path, job, report.Name, member)
					}
				}
				if len(members[at]) == 0 {
					continue
				}
				if want := guardedResults(members[at]); report.With["bazel-results"] != want {
					t.Errorf("%s:%s report %q reads bazel-results %q, not %q, which fails by name where two of its producers ran", path, job, report.Name, report.With["bazel-results"], want)
				}
				if want := coveringIf(members[at]); report.If != want {
					t.Errorf("%s:%s report %q runs on %q, not %q: after each start of its producers, whatever their tests did", path, job, report.Name, report.If, want)
				}
				// Producers that share one report never both run: each pair's if: conditions
				// contradict on one expression.
				var exclusive []string
				for i, first := range members[at] {
					for _, second := range members[at][i+1:] {
						a, b := producers[first], producers[second]
						expression, ok := exclusiveOn(body.Steps[a.index].If, body.Steps[b.index].If)
						if !ok {
							t.Errorf("%s:%s report %q is shared by %s (if: %q) and %s (if: %q), whose conditions contradict on no one expression", path, job, report.Name, first, body.Steps[a.index].If, second, body.Steps[b.index].If)
							continue
						}
						exclusive = append(exclusive, fmt.Sprintf("%s/%s on %s", first, second, expression))
					}
				}
				if len(exclusive) > 0 {
					// Where two members did produce results, the value names them, and the planner
					// refuses it on an admitted event with an error that prints it.
					both := fmt.Sprintf("both %s and %s ran", members[at][0], members[at][1])
					command := exec.Command("bash", "-c", plan)
					command.Dir = root
					command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
						"REPORT=", "OUTCOMES=", "BAZEL_RESULTS=" + both, "BAZEL_SELECTION=", "UNIT=" + report.With["unit"], "CONFIG=", "STEP_TIMEOUT_MINUTES=5",
						"GITHUB_REPOSITORY=cybermonklabs/legion", "GITHUB_EVENT_NAME=pull_request", "GITHUB_WORKFLOW_REF=cybermonklabs/legion/.github/workflows/ci.yaml@refs/heads/main"}
					output, err := command.CombinedOutput()
					if err == nil || !strings.Contains(string(output), "::error") || !strings.Contains(string(output), both) {
						t.Errorf("%s:%s report %q: the planner does not refuse %q by name: %v %s", path, job, report.Name, both, err, output)
					}
					t.Logf("shared report %s:%s %q: %s", path, job, report.Name, strings.Join(exclusive, "; "))
				}
			}
			for id, made := range producers {
				var reports []int
				for at, read := range members {
					if slices.Contains(read, id) {
						reports = append(reports, at)
					}
				}
				if len(reports) != 1 {
					t.Errorf("%s:%s %s invocation %s has %d associated reports, want one", path, job, made.kind, id, len(reports))
					continue
				}
				report := body.Steps[reports[0]]
				switch {
				case reports[0] < made.index:
					t.Errorf("%s:%s report %q runs before its producer %s", path, job, report.Name, id)
				case report.With["unit"] != made.unit:
					t.Errorf("%s:%s report %q names unit %q, and its producer %s runs unit %q", path, job, report.Name, report.With["unit"], id, made.unit)
				case strings.TrimSpace(report.With["config"]) == "":
					t.Errorf("%s:%s report %q passes no DISPATCH_RESULTS configuration", path, job, report.Name)
				case report.ContinueOnError != "true":
					t.Errorf("%s:%s report %q can fail its job", path, job, report.Name)
				case report.TimeoutMinutes == "" || report.Env["STEP_TIMEOUT_MINUTES"] != report.TimeoutMinutes:
					t.Errorf("%s:%s report %q has timeout-minutes %q and STEP_TIMEOUT_MINUTES %q: the whole step needs its bound, and the reporter its total deadline below it", path, job, report.Name, report.TimeoutMinutes, report.Env["STEP_TIMEOUT_MINUTES"])
				}
				t.Logf("%s %s:%s:%s (unit %s) -> %q: %v", made.kind, path, job, id, made.unit, report.Name, producerEvents(path))
			}
		}
	}
	for key, got := range census {
		if modeled[key] == 0 {
			t.Errorf("the workflow holds %d producer(s) of %s, of which the selector's model gives no test step", got, key)
		}
	}
	for key, want := range modeled {
		if census[key] != want {
			t.Errorf("the selector's model gives %s %d test step(s), and the workflow holds %d producer(s) of it", key, want, census[key])
		}
	}
	if common == 0 || direct == 0 {
		t.Fatalf("incomplete inventory: %d common invocations and %d direct invocations", common, direct)
	}
	t.Logf("inventory associated %d common and %d direct invocations with one report each", common, direct)
}

// readsResults finds each producer whose results output a report's bazel-results reads.
var readsResults = regexp.MustCompile(`steps\.([A-Za-z0-9_-]+)\.outputs\.results`)

// guardedResults is the bazel-results of a report of members, producers that never both run: the
// one member's results, or, for several, the first results any member produced, after a term
// for each pair that both produced results, which gives the planner a value naming the pair and
// no readable invocation, so the report fails by name rather than drop one member's results.
func guardedResults(members []string) string {
	results := func(member string) string { return "steps." + member + ".outputs.results" }
	var terms []string
	for i, first := range members {
		for _, second := range members[i+1:] {
			terms = append(terms, fmt.Sprintf("%s && %s && 'both %s and %s ran'", results(first), results(second), first, second))
		}
	}
	for _, member := range members {
		terms = append(terms, results(member))
	}
	return "${{ " + strings.Join(terms, " || ") + " }}"
}

// coveringIf is the if: of a report of members: after any cancellation-free end of the steps
// before it, wherever one of its members started Bazel.
func coveringIf(members []string) string {
	var started []string
	for _, member := range members {
		started = append(started, "steps."+member+".outputs.invoked == 'true'")
	}
	if len(started) == 1 {
		return "${{ !cancelled() && " + started[0] + " }}"
	}
	return "${{ !cancelled() && (" + strings.Join(started, " || ") + ") }}"
}

// comparison is one term of a step's if: `<expression> == '<literal>'` or `!= '<literal>'`.
var comparison = regexp.MustCompile(`^(.+?)\s*(==|!=)\s*'([^']*)'$`)

// exclusiveOn answers the expression on which two if: conditions contradict, each a plain &&
// of comparisons with literals: one says the expression is a literal that the other says it is
// not, or each names another literal. A condition of another form contradicts nothing.
func exclusiveOn(first, second string) (string, bool) {
	terms := func(condition string) [][]string {
		condition = strings.TrimSpace(condition)
		if inner, wrapped := strings.CutPrefix(condition, "${{"); wrapped {
			condition = strings.TrimSpace(strings.TrimSuffix(inner, "}}"))
		}
		if condition == "" || strings.Contains(condition, "||") || strings.Contains(condition, "(") {
			return nil
		}
		var parsed [][]string
		for _, term := range strings.Split(condition, "&&") {
			match := comparison.FindStringSubmatch(strings.TrimSpace(term))
			if match == nil {
				return nil
			}
			parsed = append(parsed, match[1:])
		}
		return parsed
	}
	for _, a := range terms(first) {
		for _, b := range terms(second) {
			if a[0] == b[0] && (a[1] != b[1] && a[2] == b[2] || a[1] == "==" && b[1] == "==" && a[2] != b[2]) {
				return a[0], true
			}
		}
	}
	return "", false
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
