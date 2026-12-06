package capacity

//ci:reads .github/workflows/*.yaml readInventoryWorkflows decodes every head workflow with yaml.v3; trigger and runner inventories read their semantic inputs
//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** recordedClasses and capturedRunnerLabels read real GitHub pages, including every page of runs-all-events.json

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// These adapters are deliberately test-only. The tests-first change has no capacity
// implementation to bind. cr-jobs binds them to production behavior, not to the
// expected tables below; its completed implementation must leave none nil.
var (
	inventoryTriggerRule  func(triggerMember) (sourceDecision, error)
	inventoryRecordedRule func(recordedClass) (sourceDecision, error)
	inventoryPoolDecision func(runnerMember) (poolDecision, error)
)

type inventoryWorkflow struct {
	Path        string
	Data        []byte
	On          yaml.Node
	Jobs        map[string]inventoryJob
	Concurrency yaml.Node
}

type inventoryJob struct {
	If       yaml.Node `yaml:"if"`
	Uses     string    `yaml:"uses"`
	RunsOn   yaml.Node `yaml:"runs-on"`
	Strategy struct {
		Matrix yaml.Node `yaml:"matrix"`
	} `yaml:"strategy"`
	Concurrency yaml.Node       `yaml:"concurrency"`
	Steps       []inventoryStep `yaml:"steps"`
}

type inventoryStep struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	Run  string `yaml:"run"`
}

func inventoryRoot() string { return filepath.Join("..", "..", "..", "..", "..") }

func readInventoryWorkflows(t *testing.T) []inventoryWorkflow {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(inventoryRoot(), ".github", "workflows", "*.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("head workflow inventory: found %d files: %v", len(paths), err)
	}
	var workflows []inventoryWorkflow
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			On          yaml.Node               `yaml:"on"`
			Jobs        map[string]inventoryJob `yaml:"jobs"`
			Concurrency yaml.Node               `yaml:"concurrency"`
		}
		if err := yaml.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if decoded.On.Kind == 0 || len(decoded.Jobs) == 0 {
			t.Fatalf("%s: no triggers or jobs decoded", path)
		}
		workflows = append(workflows, inventoryWorkflow{
			Path: ".github/workflows/" + filepath.Base(path), Data: data,
			On: decoded.On, Jobs: decoded.Jobs, Concurrency: decoded.Concurrency,
		})
	}
	return workflows
}

func nodeField(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func stringValues(node *yaml.Node) ([]string, error) {
	if node == nil || node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		return []string{node.Value}, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d: expected string or list, got %s", node.Line, node.Tag)
	}
	var values []string
	for _, child := range node.Content {
		if child.Kind != yaml.ScalarNode || child.Tag != "!!str" {
			return nil, fmt.Errorf("line %d: non-string list member", child.Line)
		}
		values = append(values, child.Value)
	}
	return values, nil
}

// A member is a workflow/trigger/activity, not merely the trigger's spelling.
// Config retains branch/path/workflow filters and cron/input definitions for the
// production adapter. Default activities are expanded rather than called "all".
type triggerMember struct {
	Workflow     string
	Event        string
	Activity     string
	Config       *yaml.Node
	WorkflowYAML []byte
}

func (m triggerMember) name() string { return m.Workflow + "#on." + m.Event + "/" + m.Activity }

var defaultActivities = map[string][]string{
	"pull_request":        {"opened", "synchronize", "reopened"},
	"pull_request_target": {"opened", "synchronize", "reopened"},
	"pull_request_review": {"submitted", "edited", "dismissed"},
	"merge_group":         {"checks_requested"},
	"workflow_run":        {"completed", "requested", "in_progress"},
	"push":                {"event"}, "delete": {"event"}, "schedule": {"cron"},
	"workflow_dispatch": {"dispatch"}, "workflow_call": {"caller"},
}

func workflowTriggers(t *testing.T, workflow inventoryWorkflow) []triggerMember {
	t.Helper()
	var triggers []struct {
		event  string
		config *yaml.Node
	}
	switch workflow.On.Kind {
	case yaml.ScalarNode:
		if workflow.On.Tag != "!!str" {
			t.Fatalf("%s: unsupported on: %s", workflow.Path, workflow.On.Tag)
		}
		triggers = append(triggers, struct {
			event  string
			config *yaml.Node
		}{workflow.On.Value, &workflow.On})
	case yaml.SequenceNode:
		for _, node := range workflow.On.Content {
			if node.Tag != "!!str" {
				t.Fatalf("%s: non-string trigger at line %d", workflow.Path, node.Line)
			}
			triggers = append(triggers, struct {
				event  string
				config *yaml.Node
			}{node.Value, node})
		}
	case yaml.MappingNode:
		for i := 0; i < len(workflow.On.Content); i += 2 {
			triggers = append(triggers, struct {
				event  string
				config *yaml.Node
			}{workflow.On.Content[i].Value, workflow.On.Content[i+1]})
		}
	default:
		t.Fatalf("%s: unsupported trigger YAML shape %d", workflow.Path, workflow.On.Kind)
	}
	var members []triggerMember
	for _, trigger := range triggers {
		activities := defaultActivities[trigger.event]
		if node := nodeField(trigger.config, "types"); node != nil {
			var err error
			activities, err = stringValues(node)
			if err != nil || len(activities) == 0 {
				t.Fatalf("%s on.%s.types: %v", workflow.Path, trigger.event, err)
			}
		}
		// Unknown events still reach the adapter by name, never disappear because
		// this test does not know GitHub's default activity vocabulary yet.
		if len(activities) == 0 {
			activities = []string{"default-activities-unclassified"}
		}
		for _, activity := range activities {
			members = append(members, triggerMember{workflow.Path, trigger.event, activity, trigger.config, workflow.Data})
		}
	}
	return members
}

type sourceRule struct {
	SourceKind  string
	ScalingRule string
	Basis       string
}

type sourceDecision struct {
	Activity      string
	CallerClass   bool
	StandaloneRun bool
	Rules         []sourceRule
}

// These are expected decisions from the event-source contract and cr-jobs, not
// the implementation's registry. Background dependence needs evidence or a bound.
var plannedSourceRules = map[string]map[string][]string{
	"pull_request":        {"selected_pr": {"arrival_copy"}, "outside_pr": {"once_at_recorded_time", "explicit_bound"}},
	"pull_request_review": {"selected_pr": {"arrival_copy"}, "outside_pr": {"once_at_recorded_time", "explicit_bound"}},
	"pull_request_target": {"selected_pr": {"arrival_copy"}, "outside_pr": {"once_at_recorded_time", "explicit_bound"}},
	"merge_group":         {"queue": {"simulated_queue"}},
	"schedule":            {"schedule": {"once_at_recorded_time"}},
	"workflow_dispatch":   {"manual": {"once_at_recorded_time", "explicit_bound"}},
	"workflow_run":        {"workflow_chain": {"parent_completion"}},
	"push":                {"branch_push": {"arrival_copy", "once_at_recorded_time", "simulated_queue", "explicit_bound"}},
	"delete":              {"queue": {"simulated_queue"}},
}

func checkSourceDecision(t *testing.T, event, activity string, got sourceDecision) {
	t.Helper()
	if got.Activity != activity {
		t.Errorf("activity rule = %q, want %q", got.Activity, activity)
	}
	if event == "workflow_call" {
		if !got.CallerClass || got.StandaloneRun || len(got.Rules) != 0 {
			t.Error("workflow_call must inherit its caller's class and must not create a standalone run/source")
		}
		return
	}
	if got.CallerClass || !got.StandaloneRun || len(got.Rules) == 0 {
		t.Error("no standalone event-source classification/scaling rule")
	}
	kinds := []string{"selected_pr", "outside_pr", "branch_push", "schedule", "manual", "workflow_chain", "queue", "carry_in"}
	scaling := []string{"arrival_copy", "once_at_recorded_time", "parent_completion", "simulated_queue", "explicit_bound"}
	for _, rule := range got.Rules {
		if !slices.Contains(kinds, rule.SourceKind) || !slices.Contains(scaling, rule.ScalingRule) || rule.Basis == "" {
			t.Errorf("unclassified source or unjustified scaling: %+v", rule)
		}
	}
	for kind, allowed := range plannedSourceRules[event] {
		if !slices.ContainsFunc(got.Rules, func(rule sourceRule) bool {
			return rule.SourceKind == kind && slices.Contains(allowed, rule.ScalingRule)
		}) {
			t.Errorf("no %s source with scaling in %v", kind, allowed)
		}
	}
}

func TestEveryWorkflowTriggerHasAnEventSourceRule(t *testing.T) {
	for _, workflow := range readInventoryWorkflows(t) {
		for _, member := range workflowTriggers(t, workflow) {
			t.Run(member.name(), func(t *testing.T) {
				if inventoryTriggerRule == nil {
					t.Errorf("%s: no capacity event-source rule (source_kind, scaling_rule, activity semantics)", member.name())
					return
				}
				got, err := inventoryTriggerRule(member)
				if err != nil {
					t.Errorf("%s: no event-source rule: %v", member.name(), err)
					return
				}
				checkSourceDecision(t, member.Event, member.Activity, got)
			})
		}
	}
}

type runnerMember struct {
	Origin string
	Label  string
	Matrix map[string]any
}

type poolDecision struct {
	Kind   string // shared, separate, or incomplete
	PoolID string
	Limit  int
	Reason string
}

var standardHostedLabels = []string{
	"ubuntu-latest", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-22.04-arm", "ubuntu-24.04-arm",
	"windows-latest", "windows-2022", "windows-2025", "windows-11-arm",
	"macos-latest", "macos-13", "macos-14", "macos-15", "macos-15-intel", "macos-26",
}

func TestEveryRunnerLabelHasAPoolDecision(t *testing.T) {
	var members []runnerMember
	for _, workflow := range readInventoryWorkflows(t) {
		for _, key := range sortedJobKeys(workflow.Jobs) {
			job := workflow.Jobs[key]
			origin := workflow.Path + "#" + key
			if job.RunsOn.Kind == 0 {
				if job.Uses == "" {
					t.Errorf("%s has neither runs-on nor a reusable workflow", origin)
				}
				continue
			}
			labels, err := runnerValues(&job.RunsOn)
			if err != nil {
				t.Errorf("%s: no pool decision: %v", origin, err)
				continue
			}
			if len(labels) == 0 {
				t.Errorf("%s: runs-on has no runner label", origin)
				continue
			}
			for _, label := range labels {
				if label == "" {
					t.Errorf("%s: empty runner label has no pool decision", origin)
					continue
				}
				if !strings.Contains(label, "${{") {
					members = append(members, runnerMember{Origin: origin, Label: label})
					continue
				}
				matrix, err := expandRunnerMatrix(&job.Strategy.Matrix)
				if err != nil {
					t.Errorf("%s runs-on %q: dynamic runner label has no resolved pool decision: %v", origin, label, err)
					continue
				}
				for _, leg := range matrix {
					resolved, err := resolveRunnerLabel(label, leg)
					if err != nil {
						t.Errorf("%s runs-on %q matrix %v: %v", origin, label, leg, err)
						continue
					}
					members = append(members, runnerMember{Origin: origin, Label: resolved, Matrix: leg})
				}
			}
		}
	}
	members = append(members, capturedRunnerLabels(t)...)
	var sharedPool string
	for i, member := range members {
		t.Run(fmt.Sprintf("%s/%s/%d", member.Origin, member.Label, i), func(t *testing.T) {
			if inventoryPoolDecision == nil {
				t.Errorf("%s label %q matrix %v: no runner pool decision", member.Origin, member.Label, member.Matrix)
				return
			}
			got, err := inventoryPoolDecision(member)
			if err != nil {
				t.Errorf("label %q: no pool decision: %v", member.Label, err)
				return
			}
			if slices.Contains(standardHostedLabels, member.Label) {
				if got.Kind != "shared" || got.PoolID == "" || got.Limit != 360 {
					t.Errorf("standard-hosted label %q: %+v, want the shared 360-slot pool", member.Label, got)
					return
				}
				if sharedPool == "" {
					sharedPool = got.PoolID
				}
				if sharedPool != got.PoolID {
					t.Errorf("label %q split the shared pool: %q != %q", member.Label, got.PoolID, sharedPool)
				}
			} else if got.Kind == "separate" {
				if got.PoolID == "" || got.Limit <= 0 || got.Reason == "" {
					t.Errorf("nonstandard label %q has no named limited pool: %+v", member.Label, got)
				}
			} else if got.Kind != "incomplete" || got.Reason == "" {
				t.Errorf("nonstandard label %q must have its own limit or explicitly incomplete coverage: %+v", member.Label, got)
			}
		})
	}
}

func sortedJobKeys(jobs map[string]inventoryJob) []string {
	keys := make([]string, 0, len(jobs))
	for key := range jobs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func runnerValues(node *yaml.Node) ([]string, error) {
	if node.Kind != yaml.MappingNode {
		return stringValues(node)
	}
	var values []string
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		if key != "labels" && key != "group" {
			return nil, fmt.Errorf("unsupported runs-on field %q", key)
		}
		labels, err := stringValues(value)
		if err != nil {
			return nil, err
		}
		for _, label := range labels {
			if key == "group" {
				label = "group:" + label
			}
			values = append(values, label)
		}
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("empty runs-on mapping")
	}
	return values, nil
}

// Include/exclude are applied to real static legs, not to text occurrences of a
// label. A matrix expression without recorded expansion is an explicit failure.
func expandRunnerMatrix(node *yaml.Node) ([]map[string]any, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("matrix is absent or dynamic: %s", node.Value)
	}
	var matrix map[string]any
	if err := node.Decode(&matrix); err != nil {
		return nil, err
	}
	axes := make([]string, 0, len(matrix))
	for key := range matrix {
		if key != "include" && key != "exclude" {
			axes = append(axes, key)
		}
	}
	sort.Strings(axes)
	legs := []map[string]any{{}}
	for _, axis := range axes {
		values, ok := matrix[axis].([]any)
		if !ok || len(values) == 0 {
			return nil, fmt.Errorf("matrix axis %s is empty or dynamic", axis)
		}
		var next []map[string]any
		for _, leg := range legs {
			for _, value := range values {
				if text, ok := value.(string); ok && strings.Contains(text, "${{") {
					return nil, fmt.Errorf("matrix axis %s has expression %q", axis, text)
				}
				copy := cloneMatrix(leg)
				copy[axis] = value
				next = append(next, copy)
			}
		}
		legs = next
	}
	for _, key := range []string{"exclude", "include"} {
		if _, exists := matrix[key]; !exists {
			continue
		}
		rows, ok := matrix[key].([]any)
		if !ok {
			return nil, fmt.Errorf("matrix %s is dynamic", key)
		}
		if key == "exclude" {
			for _, row := range rows {
				fields, ok := row.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("matrix exclude is not an object")
				}
				legs = slices.DeleteFunc(legs, func(leg map[string]any) bool { return matrixContains(leg, fields) })
			}
			continue
		}
		baseCount := len(legs)
		for _, row := range rows {
			fields, ok := row.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("matrix include is not an object")
			}
			merged := false
			if len(axes) != 0 {
				for _, leg := range legs[:baseCount] {
					compatible := true
					for _, axis := range axes {
						if value, exists := fields[axis]; exists && !reflect.DeepEqual(value, leg[axis]) {
							compatible = false
						}
					}
					if compatible {
						for k, v := range fields {
							leg[k] = v
						}
						merged = true
					}
				}
			}
			if !merged {
				legs = append(legs, cloneMatrix(fields))
			}
		}
	}
	if len(axes) == 0 && len(legs) > 1 {
		legs = legs[1:]
	}
	if len(legs) == 0 {
		return nil, fmt.Errorf("matrix expands to no runner leg")
	}
	return legs, nil
}

func cloneMatrix(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func matrixContains(leg, fields map[string]any) bool {
	for key, value := range fields {
		if !reflect.DeepEqual(value, leg[key]) {
			return false
		}
	}
	return true
}

var runnerMatrixExpression = regexp.MustCompile(`^\$\{\{\s*matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}$`)

func resolveRunnerLabel(label string, matrix map[string]any) (string, error) {
	match := runnerMatrixExpression.FindStringSubmatch(label)
	if match == nil {
		return "", fmt.Errorf("unsupported runner expression %q", label)
	}
	resolved, ok := matrix[match[1]].(string)
	if !ok || resolved == "" || strings.Contains(resolved, "${{") {
		return "", fmt.Errorf("matrix.%s is not a resolved runner label", match[1])
	}
	return resolved, nil
}

func capturedRunnerLabels(t *testing.T) []runnerMember {
	t.Helper()
	var members []runnerMember
	repositories := map[string]bool{"cybermonklabs/legion": false, "cybermonklabs/oh-my-pi": false}
	for _, dir := range []string{"../raw/testdata/captured", "testdata"} {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || filepath.Ext(path) != ".json" {
				return nil
			}
			for _, page := range readJSONPages(t, path) {
				var listing struct {
					Jobs []struct {
						ID     int64    `json:"id"`
						URL    string   `json:"url"`
						Labels []string `json:"labels"`
					} `json:"jobs"`
				}
				if err := json.Unmarshal(page, &listing); err != nil {
					continue
				} // A non-object fixture is not a jobs page.
				for _, job := range listing.Jobs {
					repo := repositoryFromAPIURL(job.URL)
					if _, ok := repositories[repo]; !ok {
						t.Errorf("%s job %d has unknown repository %q", path, job.ID, repo)
						continue
					}
					repositories[repo] = true
					for _, label := range job.Labels {
						members = append(members, runnerMember{Origin: fmt.Sprintf("%s:%s/job-%d", path, repo, job.ID), Label: label})
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for repo, found := range repositories {
		if !found {
			t.Errorf("%s: no captured job fixture contributes runner labels", repo)
		}
	}
	return members
}

func repositoryFromAPIURL(url string) string {
	_, rest, ok := strings.Cut(url, "/repos/")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// gh api --paginate writes successive real page objects. Also accept --slurp's
// outer array, so adding a paginated job capture never silently drops page two.
func readJSONPages(t *testing.T, path string) []json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var pages []json.RawMessage
	for {
		var page json.RawMessage
		err := decoder.Decode(&page)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		pages = append(pages, page)
	}
	if len(pages) == 1 && len(pages[0]) > 0 && pages[0][0] == '[' {
		var array []json.RawMessage
		if err := json.Unmarshal(pages[0], &array); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return array
	}
	return pages
}

type recordedClass struct {
	Workflow string
	Event    string
	Runs     []raw.Run
}

func TestEveryRecordedWorkflowEventClassHasASource(t *testing.T) {
	path := "../raw/testdata/captured/github/runs-all-events.json"
	classes := make(map[string]*recordedClass)
	seen := make(map[int64]bool)
	var total int
	for _, page := range readJSONPages(t, path) {
		count, runs, err := raw.ParseRuns(page)
		if err != nil {
			t.Fatalf("%s: real runs parser: %v", path, err)
		}
		if total != 0 && total != count {
			t.Errorf("%s: page totals disagree: %d != %d", path, total, count)
		}
		total = count
		// ParseRuns already validates identities, events and times. Workflow path
		// is a field cr-collect will retain; read that one currently-omitted field
		// alongside its real parser, without replacing the parser's checks.
		var paths struct {
			Runs []struct {
				ID   int64  `json:"id"`
				Path string `json:"path"`
			} `json:"workflow_runs"`
		}
		if err := json.Unmarshal(page, &paths); err != nil {
			t.Fatal(err)
		}
		for i, run := range runs {
			if paths.Runs[i].ID != run.ID || paths.Runs[i].Path == "" {
				t.Fatalf("%s run %d has no matching workflow path", path, run.ID)
			}
			if seen[run.ID] {
				t.Errorf("%s repeats run %d across pages", path, run.ID)
				continue
			}
			seen[run.ID] = true
			key := paths.Runs[i].Path + "#" + run.Event
			if classes[key] == nil {
				classes[key] = &recordedClass{Workflow: paths.Runs[i].Path, Event: run.Event}
			}
			classes[key].Runs = append(classes[key].Runs, run)
		}
	}
	if len(seen) != total || total == 0 {
		t.Errorf("%s: captured %d distinct runs of total_count %d; listing coverage is incomplete", path, len(seen), total)
	}
	// Hand readings of this capture. New classes/events are still enumerated;
	// these guard against a truncated capture masquerading as the nine-event one.
	for _, event := range []string{"push", "schedule", "workflow_dispatch", "workflow_run", "pull_request_review", "pull_request_target", "delete", "pull_request", "merge_group"} {
		found := false
		for _, class := range classes {
			if class.Event == event {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no captured %s class", path, event)
		}
	}
	keys := make([]string, 0, len(classes))
	for key := range classes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		member := *classes[key]
		t.Run(key, func(t *testing.T) {
			if inventoryRecordedRule == nil {
				t.Errorf("%s (%d recorded runs): no historical source_kind/scaling_rule", key, len(member.Runs))
				return
			}
			got, err := inventoryRecordedRule(member)
			if err != nil {
				t.Errorf("%s: no historical event-source rule: %v", key, err)
				return
			}
			checkSourceDecision(t, member.Event, "recorded", got)
		})
	}
}
