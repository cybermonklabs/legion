package release_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	repository    = "cybermonklabs/legion"
	packagesFile  = "release.yaml"
	arrivalFile   = "release-admission.yaml"
	listenerFile  = "release-envoy-listener.yaml"
	infraFile     = "release-envoy-infra.yaml"
	providerFile  = "aws-provider.yaml"
	treeGateFile  = "release-tree-tested.yaml"
	candidateFile = "image-candidate.yaml"
	workerFile    = "worker-image.yaml"
	ciFile        = "ci.yaml"
	finalSHA      = "901d96f93991b9c6999a43aac54a545979cc5ac3"
	prefixSHA     = "9f00e1a60a43dae12583577fecc17d0097f1a106"
	sharedTree    = "5eee376cb0fa84d84687399324bc0577fe115120"
	prefixTree    = "f56c7135290000429f7729d1154994766821ec6f"
	bypassHead    = "3d2dda5d5e46435948b86f1d7bd45387dc77d8b1"
	overlapHead   = "62547fb3c5fee32fccfc7d3eb6a1ab15b167b798"
	nativeCISuite = 137151360790
)

type recordedRun struct {
	id                                         int64
	name, file, event, branch, sha, conclusion string
}

var (
	stage             = recordedRun{50696953315, "CI", ciFile, "push", "automation/merge-bot/01a295dc-8c4d-7359-b509-c2aeb15ede91/1", "dacabb8296f857c183aafec4dcb95e7b98f9a263", "success"}
	nativeCI          = recordedRun{50760582330, "CI", ciFile, "merge_group", "gh-readonly-queue/main/pr-11249-b1ddce75e431fa459907f78c64122907951dd86b", "7ef78f498e5a8d54cc1781f989a7070c3aafc387", "success"}
	abortedStage      = recordedRun{50733703160, "CI", ciFile, "push", "automation/merge-bot/01a29705-c8a5-714c-9b74-512a2256cc60/1", "fe13b72b765bcacb83722449f60ef6e6ae6a9c68", "success"}
	abortedTip        = recordedRun{-5, "Release Packages", packagesFile, "push", "main", "d6168247bbf28acfb397a4d880d337e87add1879", "success"}
	prefixPush        = recordedRun{50700736581, "Release Envoy Listener", listenerFile, "push", "main", prefixSHA, "success"}
	bypassPush        = recordedRun{50568622432, "CI (main bypass check)", "main-bypass-check.yaml", "push", "main", bypassHead, "success"}
	bypassCI          = recordedRun{50568649894, "CI", ciFile, "workflow_dispatch", "main", bypassHead, "success"}
	bypassCancelled   = recordedRun{50568654781, "CI", ciFile, "workflow_dispatch", "main", bypassHead, "cancelled"}
	candidateBuild    = recordedRun{50752719042, "Release Envoy Listener · 6b2d01490e963327", listenerFile, "workflow_dispatch", "legion/INFRA-7159.reach", "6428ea7f0a32da1d56f36b5bf06ce59cab7d1da0", "success"}
	candidateReceiver = recordedRun{50753867730, "Image Candidate", candidateFile, "workflow_run", "main", "b1ddce75e431fa459907f78c64122907951dd86b", "success"}
	overlapPush       = recordedRun{50458772296, prefixPush.name, listenerFile, "push", "main", overlapHead, "success"}
	overlapDispatch   = overlapPush.as(50459561159, "workflow_dispatch")
	finalPush         = prefixPush.at(finalSHA).as(-1, "push")
	finalDispatch     = finalPush.as(-4, "workflow_dispatch")
)

func (r recordedRun) at(sha string) recordedRun             { r.sha = sha; return r }
func (r recordedRun) as(id int64, event string) recordedRun { r.id, r.event = id, event; return r }
func (r recordedRun) ended(conclusion string) recordedRun   { r.conclusion = conclusion; return r }
func (r recordedRun) on(branch string) recordedRun          { r.branch = branch; return r }
func (r recordedRun) payload() object {
	return object{"id": r.id, "name": r.name, "path": ".github/workflows/" + r.file, "event": r.event,
		"head_branch": r.branch, "head_sha": r.sha, "conclusion": r.conclusion, "run_attempt": 1,
		"head_repository": object{"full_name": repository}}
}

type stringList []string

func (l *stringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		var s string
		if err := n.Decode(&s); err != nil {
			return err
		}
		*l = []string{s}
		return nil
	}
	return n.Decode((*[]string)(l))
}

type inputSpec struct {
	Type    string
	Default any
}

type trigger struct {
	Branches         []string
	Ignore           []string `yaml:"branches-ignore"`
	Types, Workflows []string
	Inputs           map[string]inputSpec
	Outputs          map[string]struct{ Value any }
	Extra            object `yaml:",inline"`
}

type triggerMap map[string]trigger

func (m *triggerMap) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		return n.Decode((*map[string]trigger)(m))
	}
	var names stringList
	if err := n.Decode(&names); err != nil {
		return err
	}
	*m = make(triggerMap, len(names))
	for _, name := range names {
		(*m)[name] = trigger{}
	}
	return nil
}

type workflow struct {
	Name        string
	On          triggerMap
	Concurrency any
	Permissions any
	Jobs        map[string]*workflowJob
}

type workflowJob struct {
	Uses                         string
	If, Concurrency, Permissions any
	Needs                        stringList
	With, Env, Outputs           object
	Steps                        []workflowStep
}

type workflowStep struct {
	ID, Name, Uses, Run string
	If                  any
	With, Env           object
}

type workflows struct {
	root string
	docs map[string]workflow
}

func loadWorkflows(t *testing.T) workflows {
	t.Helper()
	root := os.Getenv("RELEASE_REPLAY_ROOT")
	if root == "" {
		var err error
		root, err = os.Getwd()
		must(t, err)
		for {
			if info, err := os.Stat(filepath.Join(root, ".github", "workflows")); err == nil && info.IsDir() {
				break
			}
			parent := filepath.Dir(root)
			if parent == root {
				t.Fatal("cannot find .github/workflows; set RELEASE_REPLAY_ROOT")
			}
			root = parent
		}
	}
	root, err := filepath.Abs(root)
	must(t, err)
	w := workflows{root: root, docs: make(map[string]workflow)}
	for _, file := range []string{packagesFile, arrivalFile, listenerFile, infraFile, providerFile, treeGateFile, candidateFile, workerFile, ciFile} {
		data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", file))
		must(t, err)
		if file == ciFile {
			var source struct{ Name string }
			if err := yaml.Unmarshal(data, &source); err != nil || source.Name == "" {
				t.Fatalf("%s: could not read CI workflow name: %v", file, err)
			}
			w.docs[file] = workflow{Name: source.Name}
			continue
		}
		var doc workflow
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if doc.Name == "" || len(doc.On) == 0 || len(doc.Jobs) == 0 {
			t.Fatalf("%s: missing name, triggers or jobs", file)
		}
		w.docs[file] = doc
	}
	return w
}

func (w workflows) doc(t *testing.T, file string) workflow {
	t.Helper()
	if doc, ok := w.docs[file]; ok {
		return doc
	}
	t.Fatalf("unmodelled reusable workflow %s", file)
	return workflow{}
}

func (w workflows) context(t *testing.T, run recordedRun, file string, source *recordedRun) object {
	t.Helper()
	event := object{"repository": object{"default_branch": "main"}, "action": "", "workflow_run": (recordedRun{}).payload()}
	sourceName := ""
	if source != nil {
		event["workflow_run"], event["action"] = source.payload(), "completed"
		sourceName = w.doc(t, source.file).Name
	}
	return object{"github": object{"workflow": w.doc(t, file).Name, "event_name": run.event, "ref": "refs/heads/" + run.branch,
		"ref_name": run.branch, "sha": run.sha, "run_id": strconv.FormatInt(run.id, 10), "repository": repository, "event": event,
		"token": "", "actor": "github-actions[bot]"}, "inputs": object{}, "needs": object{}, "source_name": sourceName}
}

func branchMatches(t *testing.T, branch, pattern string) bool {
	t.Helper()
	if strings.ContainsAny(pattern, "[]?+\\") {
		t.Fatalf("unmodelled branch filter %q", pattern)
	}
	glob := strings.NewReplacer(`\*\*`, `.*`, `\*`, `[^/]*`).Replace(regexp.QuoteMeta(pattern))
	return regexp.MustCompile("^" + glob + "$").MatchString(branch)
}

func receives(t *testing.T, doc workflow, ctx object) bool {
	t.Helper()
	github := ctx["github"].(object)
	key := github["event_name"].(string)
	filter, ok := doc.On[key]
	if !ok {
		return false
	}
	if len(filter.Extra) > 0 || len(filter.Outputs) > 0 {
		t.Fatalf("%s: unmodelled %s trigger filters: %v", doc.Name, key, filter.Extra)
	}
	event := github["event"].(object)
	branch := github["ref_name"].(string)
	if key == "workflow_run" {
		branch = event["workflow_run"].(object)["head_branch"].(string)
	}
	matched := filter.Branches == nil
	for _, pattern := range filter.Branches {
		negative := strings.HasPrefix(pattern, "!")
		if branchMatches(t, branch, strings.TrimPrefix(pattern, "!")) {
			matched = !negative
		}
	}
	for _, pattern := range filter.Ignore {
		if branchMatches(t, branch, pattern) {
			return false
		}
	}
	return matched && (filter.Types == nil || slices.Contains(filter.Types, event["action"].(string))) &&
		(filter.Workflows == nil || slices.Contains(filter.Workflows, ctx["source_name"].(string)))
}

func with(ctx object, key string, value any) object {
	out := maps.Clone(ctx)
	out[key] = value
	return out
}

func workflowInputs(t *testing.T, declared map[string]inputSpec, given, ctx object) object {
	t.Helper()
	out := make(object, len(declared))
	for key := range given {
		if _, ok := declared[key]; !ok {
			t.Fatalf("undeclared workflow input %s", key)
		}
	}
	for key, spec := range declared {
		v, supplied := given[key]
		if !supplied {
			v = spec.Default
		}
		v = interpolate(t, v, evaluator{context: ctx})
		switch spec.Type {
		case "string":
			if v == nil {
				v = ""
			}
			if _, ok := v.(string); !ok {
				t.Fatalf("input %s: want string, got %T", key, v)
			}
		case "boolean":
			if v == nil {
				v = false
			}
			if _, ok := v.(bool); !ok {
				t.Fatalf("input %s: want boolean, got %T", key, v)
			}
		case "number":
			if v == nil {
				v = 0
			}
			switch v.(type) {
			case int, int64, float64:
			default:
				t.Fatalf("input %s: want number, got %T", key, v)
			}
		default:
			t.Fatalf("input %s: unmodelled type %q", key, spec.Type)
		}
		out[key] = v
	}
	return out
}

func (w workflows) productionSlot(t *testing.T, run recordedRun, source *recordedRun, inputs object) (slot, object) {
	t.Helper()
	doc := w.docs[packagesFile]
	ctx := w.context(t, run, packagesFile, source)
	ctx["inputs"] = workflowInputs(t, doc.On["workflow_dispatch"].Inputs, inputs, ctx)
	if !receives(t, doc, ctx) {
		return slot{}, ctx
	}
	return readSlot(t, doc.Concurrency, ctx), ctx
}

func (w workflows) arrivalContext(t *testing.T, run recordedRun, source *recordedRun) object {
	t.Helper()
	return w.context(t, run, arrivalFile, source)
}

type slot struct {
	group    string
	cancel   bool
	capacity int
}

func readSlot(t *testing.T, raw any, ctx object) slot {
	t.Helper()
	if raw == nil {
		return slot{}
	}
	s := slot{capacity: 1}
	var group any
	switch spec := raw.(type) {
	case string:
		group = spec
	case object:
		group = spec["group"]
		for name, value := range spec {
			switch name {
			case "group":
			case "cancel-in-progress":
				var ok bool
				s.cancel, ok = interpolate(t, value, evaluator{context: ctx}).(bool)
				if !ok {
					t.Fatalf("invalid cancel-in-progress: %v", value)
				}
			case "queue":
				switch value {
				case "single":
				case "max":
					s.capacity = 100
				default:
					t.Fatalf("unmodelled queue policy %v", value)
				}
			default:
				t.Fatalf("unmodelled concurrency option %s", name)
			}
		}
	default:
		t.Fatalf("invalid concurrency: %v", raw)
	}
	s.group = strings.ToLower(expressionText(interpolate(t, group, evaluator{context: ctx})))
	if s.group == "" || s.cancel && s.capacity == 100 {
		t.Fatalf("invalid concurrency: %v", raw)
	}
	return s
}

// Arrivals are at group-request time, not workflow dispatch time.
type queue struct {
	active    map[string]int64
	pending   map[string][]int64
	cancelled []int64
}

func newQueue() *queue { return &queue{active: map[string]int64{}, pending: map[string][]int64{}} }

func (q *queue) enter(s slot, id int64) string {
	if s.group == "" {
		return "running"
	}
	active, busy := q.active[s.group]
	if !busy {
		q.active[s.group] = id
		return "running"
	}
	waiting := q.pending[s.group]
	if s.capacity == 1 && len(waiting) > 0 {
		q.cancelled = append(q.cancelled, waiting[0])
		waiting = waiting[:0]
		q.pending[s.group] = waiting
	}
	if s.cancel {
		q.cancelled = append(q.cancelled, active)
		q.active[s.group] = id
		return "running"
	}
	if len(waiting) == s.capacity {
		q.cancelled = append(q.cancelled, id)
		return "cancelled"
	}
	q.pending[s.group] = append(waiting, id)
	return "pending"
}

func (q *queue) finish(s slot) (id int64, promoted bool) {
	delete(q.active, s.group)
	waiting := q.pending[s.group]
	if len(waiting) == 0 {
		return 0, false
	}
	id = waiting[0]
	q.active[s.group], q.pending[s.group] = id, waiting[1:]
	return id, true
}

func called(job *workflowJob) string {
	const prefix = "./.github/workflows/"
	if strings.HasPrefix(job.Uses, prefix) {
		return strings.TrimPrefix(job.Uses, prefix)
	}
	return ""
}

func (w workflows) looksLikeGate(t *testing.T, job *workflowJob) bool {
	child := called(job)
	if child == treeGateFile {
		return true
	}
	for _, step := range job.Steps {
		if strings.Contains(step.Run, "release-tree-check.sh") {
			return true
		}
	}
	if child != "" {
		for _, nested := range w.doc(t, child).Jobs {
			if w.looksLikeGate(t, nested) {
				return true
			}
		}
	}
	return false
}

type names = map[string]bool

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func (w workflows) releaseJobs(t *testing.T) (gates, native names, calls map[string]string) {
	t.Helper()
	gates, native, calls = names{}, names{}, map[string]string{}
	for name, job := range w.docs[packagesFile].Jobs {
		if w.looksLikeGate(t, job) {
			gates[name] = true
		}
		for _, step := range job.Steps {
			if step.ID == "version" {
				native[name] = true
			}
		}
		if child := called(job); child == listenerFile || child == infraFile {
			calls[name] = child
		}
	}
	return
}

func jobNamed(t *testing.T, doc workflow, name string) *workflowJob {
	t.Helper()
	if job := doc.Jobs[name]; job != nil {
		return job
	}
	t.Fatalf("%s: missing job %s", doc.Name, name)
	return nil
}

func (w workflows) upstream(t *testing.T, name string) names {
	t.Helper()
	parents := names{}
	var visit func(string)
	visit = func(name string) {
		for _, dep := range jobNamed(t, w.docs[packagesFile], name).Needs {
			if !parents[dep] {
				parents[dep] = true
				visit(dep)
			}
		}
	}
	visit(name)
	if parents[name] {
		t.Fatalf("release dependency cycle via %s", name)
	}
	return parents
}

func (w workflows) assertReadOnly(t *testing.T, file, name string) {
	t.Helper()
	doc := w.doc(t, file)
	job := jobNamed(t, doc, name)
	permissions := job.Permissions
	if permissions == nil {
		permissions = doc.Permissions
	}
	perms, ok := permissions.(object)
	if !ok || slices.Contains(slices.Collect(maps.Values(perms)), any("write")) {
		t.Fatalf("%s:%s does not declare read-only permissions", file, name)
	}
	if child := called(job); child != "" {
		for name := range w.doc(t, child).Jobs {
			w.assertReadOnly(t, child, name)
		}
	}
}

type decision struct {
	status  string
	outputs object
	steps   map[string]object
}

func success(outputs object) *decision { return &decision{status: "success", outputs: outputs} }

func (d *decision) context() object {
	outputs := d.outputs
	if outputs == nil {
		outputs = object{}
	}
	return object{"result": d.status, "outputs": outputs}
}

func jobEnabled(t *testing.T, job *workflowJob, ctx object) bool {
	t.Helper()
	e := evaluator{context: ctx}
	for _, dep := range ctx["needs"].(object) {
		switch dep.(object)["result"] {
		case "failure", "skipped":
			e.failed = true
		case "cancelled":
			e.cancelled = true
		}
	}
	return condition(t, job.If, e)
}

func gateNeeds(gates names, d *decision) object {
	deps := make(object, len(gates))
	for name := range gates {
		deps[name] = d.context()
	}
	return deps
}

func (w workflows) reachedBuilds(t *testing.T, ctx object, gates, builds names, gate *decision) names {
	t.Helper()
	statuses := make(map[string]*decision)
	for name := range gates {
		statuses[name] = gate
	}
	visiting := names{}
	var visit func(string) *decision
	visit = func(name string) *decision {
		if status, ok := statuses[name]; ok {
			return status
		}
		if visiting[name] {
			t.Fatalf("release dependency cycle via %s", name)
		}
		visiting[name] = true
		job := jobNamed(t, w.docs[packagesFile], name)
		deps := object{}
		for _, dep := range job.Needs {
			if state := visit(dep); state != nil {
				deps[dep] = state.context()
			}
		}
		delete(visiting, name)
		var d *decision
		// An unfinished gate blocks the job; a completed empty pin still evaluates its condition.
		if len(deps) == len(job.Needs) {
			d = &decision{status: "skipped"}
			if jobEnabled(t, job, with(ctx, "needs", deps)) {
				d.status = "success"
			}
		}
		statuses[name] = d
		return d
	}
	reached := names{}
	for _, name := range sortedKeys(builds) {
		if d := visit(name); d != nil && d.status == "success" {
			reached[name] = true
		}
	}
	return reached
}

func (w workflows) assertNoInnerSlot(t *testing.T, file string, ctx object, outer slot, includeWorkflow bool) {
	t.Helper()
	doc := w.doc(t, file)
	check := func(holder string, raw any, scope object) {
		if readSlot(t, raw, scope).group == outer.group {
			t.Fatalf("%s: %s requests its enclosing slot %q", file, holder, outer.group)
		}
	}
	if includeWorkflow {
		check("workflow", doc.Concurrency, ctx)
	}
	for name, job := range doc.Jobs {
		deps := maps.Clone(ctx["needs"].(object))
		for _, dep := range job.Needs {
			if _, ok := deps[dep]; !ok {
				deps[dep] = success(nil).context()
			}
		}
		jobCtx := with(ctx, "needs", deps)
		check(name, job.Concurrency, jobCtx)
		if child := called(job); child != "" {
			on := w.doc(t, child).On
			inputs := workflowInputs(t, on["workflow_call"].Inputs, job.With, jobCtx)
			childCtx := with(with(ctx, "inputs", inputs), "needs", object{})
			w.assertNoInnerSlot(t, child, childCtx, outer, true)
		}
	}
}

func oneStep(t *testing.T, job *workflowJob, label string, match func(workflowStep) bool) workflowStep {
	t.Helper()
	var found []workflowStep
	for _, step := range job.Steps {
		if match(step) {
			found = append(found, step)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one %s step, found %d", label, len(found))
	}
	return found[0]
}

func oneCall(t *testing.T, doc workflow, file string) (string, *workflowJob) {
	t.Helper()
	var name string
	for key, job := range doc.Jobs {
		if called(job) == file {
			if name != "" {
				t.Fatalf("%s: multiple calls to %s", doc.Name, file)
			}
			name = key
		}
	}
	if name == "" {
		t.Fatalf("%s: no call to %s", doc.Name, file)
	}
	return name, doc.Jobs[name]
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want[T comparable](t *testing.T, what string, got, expected T) {
	t.Helper()
	if got != expected {
		t.Fatalf("%s: got %v, want %v", what, got, expected)
	}
}

func wantSlice[T comparable](t *testing.T, what string, got, expected []T) {
	t.Helper()
	if !slices.Equal(got, expected) {
		t.Fatalf("%s: got %v, want %v", what, got, expected)
	}
}

func wantNames(t *testing.T, got, expected names) {
	t.Helper()
	wantSlice(t, "publishers reached", sortedKeys(got), sortedKeys(expected))
}

func wantFinished(t *testing.T, q *queue, s slot) {
	t.Helper()
	if id, promoted := q.finish(s); promoted {
		t.Fatalf("unexpected pending run %d", id)
	}
}

func wantPromoted(t *testing.T, q *queue, s slot, expected int64) {
	t.Helper()
	if id, ok := q.finish(s); !ok || id != expected {
		t.Fatalf("promoted run: got %d (present: %v), want %d", id, ok, expected)
	}
}

func (r recordedRun) input() object { return object{"ci_run_id": fmt.Sprint(r.id)} }
