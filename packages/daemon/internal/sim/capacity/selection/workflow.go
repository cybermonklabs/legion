package selection

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Workflow is one workflow file read as data: its triggers, its inputs when it is called or
// dispatched, its concurrency and its jobs in the file's order. No step of it is ever run.
type Workflow struct {
	Path        string
	Name        string
	Triggers    []Trigger
	Calls       []Input
	Concurrency *Concurrency
	Jobs        []*Job
	jobs        map[string]*Job
}

// Trigger is one event of a workflow's `on:`: its activity types where it names them, each
// filter it names (branches, branches-ignore, tags, tags-ignore, paths, paths-ignore, workflows),
// its dispatch inputs, and a schedule's cron strings in the file's order, each as written.
type Trigger struct {
	Event    string
	Types    []string
	HasTypes bool
	Filters  map[string][]string
	Inputs   []Input
	Crons    []string
}

// ActivityTypes is the activity types the trigger starts a run for: the types it names, else the
// event's default types (none for an event that has no activity types).
func (t Trigger) ActivityTypes() []string {
	if t.HasTypes {
		return t.Types
	}
	return defaultTypes[t.Event]
}

// Input is one input a workflow declares, of workflow_call or workflow_dispatch.
type Input struct {
	Name       string
	Type       string
	Default    any
	HasDefault bool
	Required   bool
}

// Concurrency is a workflow's or a job's `concurrency:`: its group's text and its
// cancel-in-progress text with that value's YAML tag.
type Concurrency struct {
	Group     string
	Cancel    string
	CancelTag string
}

// Field is one member of a mapping a job holds as text: a `with:` or an `outputs:` member, a
// step's env, with its YAML tag, so a YAML boolean stays one.
type Field struct {
	Key  string
	Text string
	Tag  string
}

// Job is one job of a workflow.
type Job struct {
	Key         string
	Name        string
	If          string
	Needs       []string
	Uses        string
	With        []Field
	Outputs     []Field
	Concurrency *Concurrency
	Matrix      *yaml.Node
	Steps       []Step
}

// Step is one step of a job, read for the changes job's model and a dynamic matrix's
// generating step: its id, `if:`, `run:` text, `uses:`, `with:`, env, and its digest, the
// SHA-256 of the step re-encoded, which says whether a step changed between two revisions.
type Step struct {
	ID     string
	Name   string
	If     string
	Run    string
	Uses   string
	With   []Field
	Env    []Field
	Digest string
}

// ParseWorkflow reads data as the workflow at path.
func ParseWorkflow(path string, data []byte) (*Workflow, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: no workflow mapping", path)
	}
	root := doc.Content[0]
	w := &Workflow{Path: path, Name: path, jobs: map[string]*Job{}}
	if name := member(root, "name"); name != nil && name.Kind == yaml.ScalarNode {
		w.Name = name.Value
	}
	on := member(root, "on")
	if on == nil {
		return nil, fmt.Errorf("%s: no `on:`", path)
	}
	var err error
	if w.Triggers, err = triggers(on); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, trigger := range w.Triggers {
		if trigger.Event == "workflow_call" {
			w.Calls = trigger.Inputs
		}
	}
	if w.Concurrency, err = concurrency(member(root, "concurrency")); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	jobs := member(root, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: no job mapping", path)
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		job, err := parseJob(jobs.Content[i].Value, deref(jobs.Content[i+1]))
		if err != nil {
			return nil, fmt.Errorf("%s: job %s: %w", path, jobs.Content[i].Value, err)
		}
		w.Jobs = append(w.Jobs, job)
		w.jobs[job.Key] = job
	}
	for _, job := range w.Jobs {
		for _, need := range job.Needs {
			if w.jobs[need] == nil {
				return nil, fmt.Errorf("%s: job %s needs %s, which the file does not hold", path, job.Key, need)
			}
		}
	}
	return w, nil
}

// Job is the job keyed key, or nil.
func (w *Workflow) Job(key string) *Job { return w.jobs[key] }

// Trigger is the workflow's trigger for event, or nil.
func (w *Workflow) Trigger(event string) *Trigger {
	for i := range w.Triggers {
		if w.Triggers[i].Event == event {
			return &w.Triggers[i]
		}
	}
	return nil
}

func deref(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

func member(node *yaml.Node, key string) *yaml.Node {
	node = deref(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return deref(node.Content[i+1])
		}
	}
	return nil
}

func scalar(node *yaml.Node) (string, string, bool) {
	node = deref(node)
	if node == nil || node.Kind != yaml.ScalarNode {
		return "", "", false
	}
	return node.Value, node.ShortTag(), true
}

func strings1(node *yaml.Node) ([]string, error) {
	node = deref(node)
	if node == nil || node.ShortTag() == "!!null" {
		return nil, nil
	}
	if node.Kind == yaml.ScalarNode {
		return []string{node.Value}, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d: a list of names is neither a name nor a list", node.Line)
	}
	values := make([]string, 0, len(node.Content))
	for _, child := range node.Content {
		child = deref(child)
		if child.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("line %d: a list member is no name", child.Line)
		}
		values = append(values, child.Value)
	}
	return values, nil
}

var filterKeys = []string{"branches", "branches-ignore", "tags", "tags-ignore", "paths", "paths-ignore", "workflows"}

func triggers(on *yaml.Node) ([]Trigger, error) {
	switch on.Kind {
	case yaml.ScalarNode:
		return []Trigger{{Event: on.Value}}, nil
	case yaml.SequenceNode:
		names, err := strings1(on)
		if err != nil {
			return nil, err
		}
		out := make([]Trigger, len(names))
		for i, name := range names {
			out[i] = Trigger{Event: name}
		}
		return out, nil
	case yaml.MappingNode:
	default:
		return nil, errors.New("`on:` is neither an event, a list nor a mapping")
	}
	var out []Trigger
	for i := 0; i+1 < len(on.Content); i += 2 {
		t := Trigger{Event: on.Content[i].Value}
		config := deref(on.Content[i+1])
		if config.Kind == yaml.MappingNode {
			if types := member(config, "types"); types != nil {
				names, err := strings1(types)
				if err != nil {
					return nil, fmt.Errorf("on.%s.types: %w", t.Event, err)
				}
				t.Types, t.HasTypes = names, true
			}
			for _, key := range filterKeys {
				if node := member(config, key); node != nil {
					patterns, err := strings1(node)
					if err != nil {
						return nil, fmt.Errorf("on.%s.%s: %w", t.Event, key, err)
					}
					if t.Filters == nil {
						t.Filters = map[string][]string{}
					}
					t.Filters[key] = patterns
				}
			}
			if inputs := member(config, "inputs"); inputs != nil && inputs.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(inputs.Content); j += 2 {
					in := Input{Name: inputs.Content[j].Value}
					spec := deref(inputs.Content[j+1])
					if text, _, ok := scalar(member(spec, "type")); ok {
						in.Type = text
					}
					if text, _, ok := scalar(member(spec, "required")); ok {
						in.Required = text == "true"
					}
					if value := member(spec, "default"); value != nil {
						in.Default, in.HasDefault = yamlValue(value), true
					}
					t.Inputs = append(t.Inputs, in)
				}
			}
		}
		// A schedule's `on:` member is a list of `cron:` entries, not a mapping; GitHub starts the
		// workflow at each one's calendar times.
		if t.Event == "schedule" && config.Kind == yaml.SequenceNode {
			for j, entry := range config.Content {
				cron, _, ok := scalar(member(entry, "cron"))
				if !ok || cron == "" {
					return nil, fmt.Errorf("on.schedule[%d] names no cron", j)
				}
				t.Crons = append(t.Crons, cron)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func concurrency(node *yaml.Node) (*Concurrency, error) {
	node = deref(node)
	if node == nil {
		return nil, nil
	}
	if text, _, ok := scalar(node); ok {
		return &Concurrency{Group: text}, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("`concurrency:` is neither a group nor a mapping")
	}
	group, _, ok := scalar(member(node, "group"))
	if !ok {
		return nil, errors.New("`concurrency:` has no group")
	}
	c := &Concurrency{Group: group}
	if text, tag, ok := scalar(member(node, "cancel-in-progress")); ok {
		c.Cancel, c.CancelTag = text, tag
	}
	return c, nil
}

func fields(node *yaml.Node) ([]Field, error) {
	node = deref(node)
	if node == nil {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: no mapping", node.Line)
	}
	out := make([]Field, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		value := deref(node.Content[i+1])
		f := Field{Key: node.Content[i].Value}
		if text, tag, ok := scalar(value); ok {
			f.Text, f.Tag = text, tag
		} else {
			encoded, err := yaml.Marshal(value)
			if err != nil {
				return nil, err
			}
			f.Text, f.Tag = string(encoded), "!!map"
		}
		out = append(out, f)
	}
	return out, nil
}

func parseJob(key string, node *yaml.Node) (*Job, error) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, errors.New("no job mapping")
	}
	job := &Job{Key: key}
	job.Name, _, _ = scalar(member(node, "name"))
	job.If, _, _ = scalar(member(node, "if"))
	job.Uses, _, _ = scalar(member(node, "uses"))
	var err error
	if job.Needs, err = strings1(member(node, "needs")); err != nil {
		return nil, err
	}
	if job.With, err = fields(member(node, "with")); err != nil {
		return nil, err
	}
	if job.Outputs, err = fields(member(node, "outputs")); err != nil {
		return nil, err
	}
	if job.Concurrency, err = concurrency(member(node, "concurrency")); err != nil {
		return nil, err
	}
	if strategy := member(node, "strategy"); strategy != nil {
		job.Matrix = member(strategy, "matrix")
	}
	if steps := member(node, "steps"); steps != nil && steps.Kind == yaml.SequenceNode {
		for _, s := range steps.Content {
			s = deref(s)
			step := Step{}
			step.ID, _, _ = scalar(member(s, "id"))
			step.Name, _, _ = scalar(member(s, "name"))
			step.If, _, _ = scalar(member(s, "if"))
			step.Run, _, _ = scalar(member(s, "run"))
			step.Uses, _, _ = scalar(member(s, "uses"))
			if step.With, err = fields(member(s, "with")); err != nil {
				return nil, err
			}
			if step.Env, err = fields(member(s, "env")); err != nil {
				return nil, err
			}
			encoded, err := yaml.Marshal(s)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(encoded)
			step.Digest = hex.EncodeToString(sum[:])
			job.Steps = append(job.Steps, step)
		}
	}
	return job, nil
}

// yamlValue is a YAML node as an expression value: null, a boolean, a number, a string, an
// array or an object.
func yamlValue(node *yaml.Node) any {
	node = deref(node)
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!null":
			return nil
		case "!!bool":
			var b bool
			if node.Decode(&b) == nil {
				return b
			}
		case "!!int":
			var n int64
			if node.Decode(&n) == nil {
				return float64(n)
			}
		case "!!float":
			var f float64
			if node.Decode(&f) == nil {
				return f
			}
		}
		return node.Value
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			out = append(out, yamlValue(child))
		}
		return out
	case yaml.MappingNode:
		out := make(map[string]any, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			out[node.Content[i].Value] = yamlValue(node.Content[i+1])
		}
		return out
	}
	return nil
}

// fieldValue is a `with:` or an input's value as written: a YAML boolean or number as one, and a
// string through the expression evaluator.
func fieldValue(f Field, scope *Scope) (any, error) {
	switch f.Tag {
	case "!!bool":
		return strings.EqualFold(f.Text, "true"), nil
	case "!!int", "!!float":
		n, err := strconv.ParseFloat(f.Text, 64)
		if err == nil {
			return n, nil
		}
	case "!!null":
		return nil, nil
	}
	return Evaluate(f.Text, scope)
}

// typedInput is value as an input of kind declares it: a boolean input reads "true" as true, a
// number input reads a number, and a string input reads text.
func typedInput(kind string, value any) any {
	switch kind {
	case "boolean":
		switch v := value.(type) {
		case bool:
			return v
		case string:
			return strings.EqualFold(strings.TrimSpace(v), "true")
		}
		return truthy(value)
	case "number":
		return toNumber(value)
	case "string":
		return toString(value)
	}
	return value
}

// localCall is the path a job's `uses:` names in its own repository, `.github/workflows/<file>`,
// or "" for a call into another repository or no call.
func localCall(uses string) string {
	if strings.HasPrefix(uses, "./") {
		return strings.TrimPrefix(uses, "./")
	}
	return ""
}

var remoteCall = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(\.github/workflows/[^@]+)@(.+)$`)

// CalledFiles is every local workflow the file calls from a job, in the order its jobs call them.
func (w *Workflow) CalledFiles() []string {
	var out []string
	seen := map[string]bool{}
	for _, job := range w.Jobs {
		if path := localCall(job.Uses); path != "" && !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	return out
}

// ReadsGenerator says whether a workflow's selection reads the filter generator's output: one
// of its jobs runs the paths filter over the generated file, as ci.yaml's changes job does.
func (w *Workflow) ReadsGenerator() bool {
	for _, job := range w.Jobs {
		if changesJob(job) {
			return true
		}
	}
	return false
}
