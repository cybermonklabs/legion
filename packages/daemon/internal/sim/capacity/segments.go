package capacity

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The parts of a trace (Segment.Part): the intrinsic part, placed at its offset on the job's own
// clock; the state-driven part, which the modeled wait or check post that makes it generates; and
// a request whose part the record cannot say, which is placed in neither and makes its job's
// contribution incomplete.
const (
	PartIntrinsic        = "intrinsic"
	PartStateDriven      = "state_driven"
	PartTimingIncomplete = "timing_incomplete"
)

// CheckPostAction is the composite action whose step posts a failing ci-ok
// (.github/actions/ci-ok-report/action.yml): the last step of every job of ci.yaml but `changes`
// and the exempt ones, and of each job of a workflow ci.yaml calls. A request it sends is
// state-driven: the modeled check post generates it.
const CheckPostAction = "./.github/actions/ci-ok-report"

// StateCheckPost is the kind of a check-post step; a wait step's kind is its WaitStep's Rule.
const StateCheckPost = "ci_ok_report_post"

// stepPrecision is the precision of GitHub's step times: a request assigned to a part by its time
// lies more than this from each end of a state-driven step's recorded interval.
const stepPrecision = time.Second

// Segment is one request's part, by its request_seq: the step that sent it where the record names
// one, the kind of a state-driven step (a wait step's rule, or StateCheckPost), and how the part
// was read, or why it is timing-incomplete.
type Segment struct {
	RequestSeq int64
	Part       string
	Step       string
	Kind       string
	Reason     string
}

// StateStep is one step of a trace's job at its recorded workflow revision, as the job's collected
// steps record it: its index among the job's steps and its name, its kind where it is state-driven
// (a wait step's rule, or StateCheckPost; "" for an intrinsic step), the key of its WaitStep
// (<workflow>#<job>, "" for any other step, whose span stays inside the job's intrinsic time),
// whether it ran (false where it was skipped), and its recorded interval as offsets from the
// inventory start I, Known false where the collected steps do not place it.
type StateStep struct {
	Index    int
	Name     string
	Kind     string
	WaitKey  string
	Ran      bool
	Known    bool
	From, To time.Duration
}

// segment reads each request's part (Segment) from the trace binding's request_steps. A step_key
// is the sending step's GITHUB_ACTION, and its candidates are the job's steps and the inner steps
// of each local composite action a job step uses, at the trace's proven workflow revision
// (stepCandidates); an inner step takes the part of the job step that uses its composite action,
// state-driven for a wait step or a check-post step and intrinsic for any other. Where every
// candidate the key names gives one part, the request takes it; where they give different parts,
// only time decides, among those candidates alone (resolveKey). Only a request with a null key is
// assigned by its time against every state-driven step of the job, by more than a second from each
// end of its recorded interval. Every other request is timing-incomplete and named: a key that names
// no step, a key whose candidates' parts its time does not settle, a null-key request within a
// second of a state-driven step's boundary, and each request of a job whose steps were not read or
// whose workflow, or a local action's definition, the input does not hold at its revision.
func (t *BoundTrace) segment(in Inputs) {
	requests := slices.Clone(t.Job.Requests)
	slices.SortFunc(requests, func(a, b TraceRequest) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
	def, path, own, why := t.jobDefinition(in)
	if why == "" && len(t.Inventory.Steps) == 0 {
		why = fmt.Sprintf("job %d's steps were not read", t.Inventory.ID)
	}
	var candidates []stepCandidate
	if why == "" {
		t.Steps = jobSteps(def, path, own, *t.Inventory)
		candidates, why = stepCandidates(def, selection.SourceFiles(in.Repositories[t.Job.Repository].Sources), t.Job.Repository, t.Revision)
	}
	for _, r := range requests {
		s := Segment{RequestSeq: r.RequestSeq, Part: PartTimingIncomplete}
		key := t.Binding.stepKeyOf(r.RequestSeq)
		switch {
		case why != "":
			s.Reason = why
		case key != nil:
			s.resolveKey(*key, r.OffsetNS, candidates, t.Steps)
		case r.OffsetNS == nil:
			s.Reason = "it names no step and has no offset, so its part is unknown"
		default:
			s.byTime(time.Duration(*r.OffsetNS), t.Steps)
		}
		t.Segments = append(t.Segments, s)
	}
}

// resolveKey gives a keyed request recorded at offset (nil where it has none) its part from the
// job steps its key's candidates are or are inside: the part they all give (any intrinsic steps, or
// one state-driven step, whose recorded interval must be placed), or, where they give different
// parts, the part of the one candidate step whose recorded interval holds the request while every
// other candidate's does not, each by more than stepPrecision from its ends.
func (s *Segment) resolveKey(key string, offset *int64, candidates []stepCandidate, steps []StateStep) {
	var named []int
	for _, c := range candidates {
		if c.key == key && !slices.Contains(named, c.step) {
			named = append(named, c.step)
		}
	}
	if len(named) == 0 {
		s.Reason = fmt.Sprintf("its step_key %q names no step of the job or of a local composite action it uses", key)
		return
	}
	stepNames := func() string {
		var names []string
		for _, i := range named {
			names = append(names, strconv.Quote(steps[i].Name))
		}
		return strings.Join(names, ", ")
	}
	intrinsic := !slices.ContainsFunc(named, func(i int) bool { return steps[i].Kind != "" })
	switch {
	case intrinsic:
		s.Part, s.Step, s.Reason = PartIntrinsic, steps[named[0]].Name, fmt.Sprintf("its step_key %q names the intrinsic step %s", key, stepNames())
		return
	case len(named) == 1:
		st := steps[named[0]]
		s.Step = st.Name
		if !st.Ran || !st.Known {
			s.Reason = fmt.Sprintf("its step_key %q names the state-driven step %q, whose recorded interval the collected steps do not place", key, st.Name)
			return
		}
		s.Part, s.Kind, s.Reason = PartStateDriven, st.Kind, fmt.Sprintf("its step_key %q names the state-driven step %q", key, st.Name)
		return
	case offset == nil:
		s.Reason = fmt.Sprintf("its step_key %q names the steps %s of different parts, and it has no offset to tell them apart", key, stepNames())
		return
	}
	at := time.Duration(*offset)
	inside := -1
	for _, i := range named {
		st := steps[i]
		switch {
		case !st.Ran:
			continue
		case !st.Known:
			s.Reason = fmt.Sprintf("its step_key %q names the steps %s of different parts, and the collected steps do not place %q", key, stepNames(), st.Name)
			return
		case at > st.From+stepPrecision && at < st.To-stepPrecision:
			inside = i
		case at >= st.From-stepPrecision && at <= st.To+stepPrecision:
			s.Reason = fmt.Sprintf("its step_key %q names the steps %s of different parts, and it lies within %s of an end of %q", key, stepNames(), stepPrecision, st.Name)
			return
		}
	}
	if inside < 0 {
		s.Reason = fmt.Sprintf("its step_key %q names the steps %s of different parts, and it lies inside none of them", key, stepNames())
		return
	}
	st := steps[inside]
	s.Step, s.Reason = st.Name, fmt.Sprintf("its step_key %q names the steps %s of different parts, and it lies inside %q alone", key, stepNames(), st.Name)
	if st.Kind == "" {
		s.Part = PartIntrinsic
		return
	}
	s.Part, s.Kind = PartStateDriven, st.Kind
}

// byTime gives a null-key request at offset the part its time says against the state-driven
// steps: inside one's recorded interval, or outside every one's, by more than stepPrecision from
// each end.
func (s *Segment) byTime(offset time.Duration, steps []StateStep) {
	for _, st := range steps {
		switch {
		case st.Kind == "" || !st.Ran:
			continue
		case !st.Known:
			s.Reason = fmt.Sprintf("it names no step, and the collected steps do not place the state-driven step %q", st.Name)
			return
		case offset > st.From+stepPrecision && offset < st.To-stepPrecision:
			s.Part, s.Step, s.Kind, s.Reason = PartStateDriven, st.Name, st.Kind, fmt.Sprintf("it names no step and lies inside the recorded interval of %q", st.Name)
			return
		case offset >= st.From-stepPrecision && offset <= st.To+stepPrecision:
			s.Reason = fmt.Sprintf("it names no step and lies within %s of an end of the recorded interval of %q", stepPrecision, st.Name)
			return
		}
	}
	s.Part, s.Reason = PartIntrinsic, "it names no step and lies outside every state-driven step's recorded interval"
}

// stepCandidate is one step a step_key can name: the GITHUB_ACTION it takes, and the index of the
// job step it is, or that uses the local composite action it is an inner step of.
type stepCandidate struct {
	key  string
	step int
}

// actionStep is a step as its GITHUB_ACTION is formed: its id, its `run:` text, its `uses:`.
type actionStep struct {
	ID   string `yaml:"id"`
	Run  string `yaml:"run"`
	Uses string `yaml:"uses"`
}

// actionKeys is the GITHUB_ACTION each step of one list (a job's, or a composite action's own)
// takes, as GitHub documents the variable ("The name of the action currently running, or the id of
// a step", in the variables reference of GitHub Actions): its id where it has one; else `__run`
// for a step that runs a script, and `__<owner>_<repo>`, with special characters removed, for a
// step that uses a repository's action; and a name the list uses again takes the suffix `_2`,
// `_3` and so on, its sequence number. A local or Docker action's step with no id takes a name
// that documentation does not give, and so no key here ("").
func actionKeys(steps []actionStep) []string {
	keys := make([]string, len(steps))
	seen := map[string]int{}
	for i, step := range steps {
		if step.ID != "" {
			keys[i] = step.ID
			continue
		}
		name := ""
		switch {
		case step.Run != "":
			name = "__run"
		case step.Uses != "" && !strings.HasPrefix(step.Uses, "./") && !strings.HasPrefix(step.Uses, "docker://"):
			reference, _, _ := strings.Cut(step.Uses, "@")
			if parts := strings.Split(reference, "/"); len(parts) >= 2 {
				name = "__" + actionName.ReplaceAllString(parts[0], "") + "_" + actionName.ReplaceAllString(parts[1], "")
			}
		}
		if name == "" {
			continue
		}
		if seen[name]++; seen[name] > 1 {
			name = fmt.Sprintf("%s_%d", name, seen[name])
		}
		keys[i] = name
	}
	return keys
}

// actionName is what GitHub removes from an owner or a repository name to form a GITHUB_ACTION.
var actionName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// stepCandidates is every step a step_key of the job def can name, at revision of repository as
// files hold it: each job step, and each inner step of each local composite action a job step
// uses, and of the local composite actions those use, each its own list of names. Where the
// input does not hold a local action's definition, why says so: the keys its steps take are not
// known.
func stepCandidates(def *selection.Job, files selection.SourceFiles, repository, revision string) ([]stepCandidate, string) {
	var out []stepCandidate
	job := make([]actionStep, len(def.Steps))
	for i, step := range def.Steps {
		job[i] = actionStep{ID: step.ID, Run: step.Run, Uses: step.Uses}
	}
	for i, key := range actionKeys(job) {
		if key != "" {
			out = append(out, stepCandidate{key: key, step: i})
		}
	}
	var inner func(step int, uses string, seen []string) string
	inner = func(step int, uses string, seen []string) string {
		dir, local := strings.CutPrefix(uses, "./")
		if !local {
			return ""
		}
		dir = path.Clean(dir)
		if slices.Contains(seen, dir) {
			return ""
		}
		var data []byte
		for _, name := range []string{dir + "/action.yml", dir + "/action.yaml"} {
			if content, err := files.Workflow(repository, name, revision); err == nil {
				data = content
				break
			}
		}
		if data == nil {
			return fmt.Sprintf("the input holds no definition of the local action %s at %s, so the step keys its steps take are not known", dir, revision)
		}
		var action struct {
			Runs struct {
				Steps []actionStep `yaml:"steps"`
			} `yaml:"runs"`
		}
		if err := yaml.Unmarshal(data, &action); err != nil {
			return fmt.Sprintf("the local action %s at %s does not parse: %v", dir, revision, err)
		}
		for j, key := range actionKeys(action.Runs.Steps) {
			if key != "" {
				out = append(out, stepCandidate{key: key, step: step})
			}
			if why := inner(step, action.Runs.Steps[j].Uses, append(seen, dir)); why != "" {
				return why
			}
		}
		return ""
	}
	for i, step := range def.Steps {
		if why := inner(i, step.Uses, nil); why != "" {
			return nil, why
		}
	}
	return out, ""
}

// jobSteps is each step of def, the job own of the workflow at path, with its kind and its recorded
// interval from job's collected steps, matched by name as IntrinsicDuration matches a wait step: a
// step the collected steps list as skipped did not run, and one they do not list by its name, or
// list started with no recorded times, is not placed.
func jobSteps(def *selection.Job, path, own string, job raw.Job) []StateStep {
	var out []StateStep
	for i, step := range def.Steps {
		st := StateStep{Index: i, Name: step.Name, Ran: true}
		for _, wait := range WaitSteps {
			if wait.Workflow == path && wait.Job == own && runsScript(step.Run, wait.Script, wait.Argument) {
				st.Kind, st.WaitKey = wait.Rule, wait.Workflow+"#"+wait.Job
			}
		}
		if st.Kind == "" && step.Uses == CheckPostAction {
			st.Kind = StateCheckPost
		}
		if j := slices.IndexFunc(job.Steps, func(s raw.Step) bool { return s.Name == step.Name }); step.Name != "" && j >= 0 {
			recorded := job.Steps[j]
			skipped := recorded.Conclusion != nil && *recorded.Conclusion == "skipped"
			started := recorded.Status == "completed" || recorded.Status == "in_progress" || recorded.Started != nil
			st.Ran = !skipped && started
			st.Known = !st.Ran || recorded.Timed()
			if st.Ran && st.Known {
				st.From, st.To = recorded.Started.Sub(*job.Started), recorded.Completed.Sub(*job.Started)
			}
		}
		out = append(out, st)
	}
	return out
}

// jobDefinition is the definition of the trace's job in its workflow at the trace's proven
// workflow revision, with the path of the workflow that defines it and its own key: a called job's
// key is its caller's key, a slash, and its own, and the caller's `uses:` names the called file.
// Where the revision is not proven or the input does not hold the file, why says so.
func (t *BoundTrace) jobDefinition(in Inputs) (*selection.Job, string, string, string) {
	if t.Revision == "" {
		return nil, "", "", "the trace's workflow revision is not proven, so its steps cannot be resolved"
	}
	files := selection.SourceFiles(in.Repositories[t.Job.Repository].Sources)
	path := t.Run.Path
	parts := strings.Split(t.Job.JobKey, "/")
	for i, part := range parts {
		data, err := files.Workflow(t.Job.Repository, path, t.Revision)
		if err != nil {
			return nil, "", "", fmt.Sprintf("its steps cannot be resolved: %v", err)
		}
		w, err := selection.ParseWorkflow(path, data)
		if err != nil {
			return nil, "", "", fmt.Sprintf("its steps cannot be resolved: %v", err)
		}
		key := strings.TrimSpace(part)
		def := w.Job(key)
		switch {
		case def == nil:
			return nil, "", "", fmt.Sprintf("%s at %s has no job %s", path, t.Revision, key)
		case i == len(parts)-1:
			return def, path, key, ""
		}
		called, local := strings.CutPrefix(def.Uses, "./")
		if !local {
			return nil, "", "", fmt.Sprintf("job %s of %s calls %q, no workflow of the repository", key, path, def.Uses)
		}
		path = called
	}
	return nil, "", "", "the trace names no job key"
}

// segmentOf is the trace's segment of the request with seq.
func (t BoundTrace) segmentOf(seq int64) Segment {
	i := slices.IndexFunc(t.Segments, func(s Segment) bool { return s.RequestSeq == seq })
	if i < 0 {
		return Segment{RequestSeq: seq, Part: PartTimingIncomplete, Reason: "its part was not read"}
	}
	return t.Segments[i]
}
