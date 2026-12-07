package selection

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The statuses of a run's selection and of a job in it.
const (
	StatusRun        = "run"
	StatusNoRun      = "no_run"
	StatusIncomplete = "incomplete"
	StatusFault      = "fault"

	JobSelected   = "selected"
	JobSkipped    = "skipped"
	JobIncomplete = "incomplete"
)

// ReasonCancellationOrderUnknown means a condition differs before and after cancellation,
// but the inputs do not establish which evaluation applies.
const ReasonCancellationOrderUnknown = "cancelled_job_condition_unknown"

const cancellationOrderEvidence = "the record does not place the job's condition evaluation before or after the workflow cancellation"

// maxCallDepth bounds how deep reusable workflows call each other, as GitHub bounds it.
const maxCallDepth = 10

// Event is one event a workload sees, as a selection reads it: its name and activity type, the
// run's ref, commit, id and attempt, the branch its filters read with whether the record knows
// it, a pushed tag, a workflow_run's triggering workflow, its payload (github.event, each value
// the record holds and an Unheld for each it does not), a dispatch's inputs and its changed paths.
type Event struct {
	Repository string
	Name       string
	Action     string
	Ref        string
	SHA        string
	RunID      string
	Attempt    int
	Branch     string
	BranchRead bool
	Tag        string
	Workflow   string
	Payload    map[string]any
	Inputs     any
	Paths      []string
	PathsRead  bool
	PathsGap   string
}

func (ev Event) github() map[string]any {
	held := func(text, what string) any {
		if text == "" {
			return Unheld{What: what}
		}
		return text
	}
	attempt := any(Unheld{What: "the run's attempt"})
	if ev.Attempt > 0 {
		attempt = strconv.Itoa(ev.Attempt)
	}
	payload := ev.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	return map[string]any{
		"event_name":  ev.Name,
		"run_attempt": attempt,
		"run_id":      held(ev.RunID, "the run's id"),
		"ref":         held(ev.Ref, "the run's ref"),
		"sha":         held(ev.SHA, "the run's commit"),
		"repository":  ev.Repository,
		"event":       payload,
	}
}

func (ev Event) trigger() TriggerEvent {
	return TriggerEvent{Name: ev.Name, Action: ev.Action, Branch: ev.Branch, BranchRead: ev.BranchRead, Tag: ev.Tag,
		Workflow: ev.Workflow, Paths: ev.Paths, PathsRead: ev.PathsRead, PathsGap: ev.PathsGap}
}

// inputs is the workflow's inputs context for the event: a dispatch's inputs as the record holds
// them, typed and defaulted as the file declares them, and no input for any other event.
func (ev Event) inputs(w *Workflow) any {
	if ev.Name != "workflow_dispatch" {
		return map[string]any{}
	}
	if unheld, ok := ev.Inputs.(Unheld); ok {
		return unheld
	}
	given, ok := ev.Inputs.(map[string]any)
	if !ok {
		return Unheld{What: "the dispatch's inputs"}
	}
	out := Strict{}
	if trigger := w.Trigger("workflow_dispatch"); trigger != nil {
		for _, in := range trigger.Inputs {
			value, held := given[in.Name]
			if !held && in.HasDefault {
				value = in.Default
			}
			out[in.Name] = typedInput(in.Type, value)
		}
	}
	return out
}

// Files reads the workflow files a selection evaluates, each at its revision, or says why one is
// unreadable.
type Files interface {
	Workflow(repository, path, revision string) ([]byte, error)
}

// MatrixKey names a dynamic matrix: its workflow and job, and the digest of the step whose
// output builds it, so a recorded expansion stands for a revision only where that step is
// unchanged.
type MatrixKey struct {
	Workflow  string
	Job       string
	Generator string
}

// RecordedMatrix is a dynamic matrix's legs as a recorded run of that generating step named them.
type RecordedMatrix struct {
	Run   int64
	Names []string
}

// OutputKey names the outputs a job other than the changes job sets from its own steps, as a
// recorded run of that job at that revision for an event of that kind gave them.
type OutputKey struct {
	Workflow string
	Revision string
	Job      string
	Event    string
}

// Request is one selection: a workflow at its revision, the event, where its files come from, the
// changes job's inputs, the run's referenced workflows (each called file's revision), and the
// recorded expansions and outputs a selection may take from a recorded run. For a recorded run,
// Results is each recorded job's conclusion by its check name and Cancelled says the run ended
// cancelled. CancellationAt supplies an independently established workflow cancellation state
// when a job's condition was evaluated. Keys are "<root workflow>:<full JobSelection.Key>",
// including every reusable caller. A present false means known before cancellation, true means
// known after it, and absence is unknown in a cancelled run. Recorded job conclusions never
// populate this map. Status functions retain established ancestry through skipped jobs.
// Outcomes remain available to descendants, but never choose an ambiguous condition's answer.
type Request struct {
	Workflow       string
	Revision       string
	Event          Event
	Files          Files
	Changes        *Changes
	Referenced     []raw.ReferencedWorkflow
	Matrices       map[MatrixKey]RecordedMatrix
	Outputs        map[OutputKey]map[string]string
	Results        map[string]string
	Cancelled      bool
	CancellationAt map[string]bool
}

// Gap is one thing a selection could not decide: its subject, why, and where the record lacks the
// evidence that would decide it, what that evidence is.
type Gap struct {
	Subject string `json:"subject"`
	Reason  string `json:"reason"`
	Missing string `json:"missing,omitempty"`
}

// Group is an evaluated concurrency group and its cancel-in-progress rule, which the job model
// runs GitHub's rule on.
type Group struct {
	Group            string `json:"group"`
	CancelInProgress bool   `json:"cancel_in_progress"`
}

// MatrixValue is one value of a matrix leg, in GitHub's axis order.
type MatrixValue struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

// JobSelection is one job of a run's selection: its key from the run's workflow down through
// each call (caller/job), its check name as GitHub renders it, the file and revision it is in,
// its matrix leg, the jobs it waits for, its concurrency, and whether it is selected, skipped or
// incomplete with why. A leg of a dynamic matrix taken from a recorded run names that run. A job
// that calls a workflow (Calls, the called file) has no check of its own: its called jobs follow
// it, named under it.
type JobSelection struct {
	Key         string        `json:"key"`
	Name        string        `json:"name"`
	Workflow    string        `json:"workflow"`
	Revision    string        `json:"revision"`
	Matrix      []MatrixValue `json:"matrix"`
	Needs       []string      `json:"needs"`
	Concurrency *Group        `json:"concurrency"`
	Status      string        `json:"status"`
	Reason      string        `json:"reason,omitempty"`
	RecordedRun int64         `json:"recorded_run,omitempty"`
	Calls       string        `json:"calls,omitempty"`
}

// FilterUse is the generator run a selection's changes job read: its directory in the selection
// input, its precision label and the base the step measured the change against.
type FilterUse struct {
	Directory string `json:"directory"`
	Label     string `json:"label"`
	Base      string `json:"base"`
}

// Selection is what one workflow at one revision starts for one event: whether its trigger
// starts it, its concurrency, its jobs, the filters its changes job read, and each thing it
// could not decide. Status is run, no_run or incomplete.
type Selection struct {
	Workflow    string          `json:"workflow"`
	Revision    string          `json:"revision"`
	Status      string          `json:"status"`
	Trigger     TriggerDecision `json:"trigger"`
	Concurrency *Group          `json:"concurrency"`
	Jobs        []JobSelection  `json:"jobs"`
	Filters     *FilterUse      `json:"filters"`
	Incomplete  []Gap           `json:"incomplete"`
}

func (s *Selection) gap(subject, reason string) {
	s.Incomplete = append(s.Incomplete, Gap{Subject: subject, Reason: reason})
	s.Status = StatusIncomplete
}

// Names is the check name of each job the selection starts, in its order: a job that calls a
// workflow has none of its own, and its called jobs are named.
func (s Selection) Names() []string {
	var names []string
	for _, job := range s.Jobs {
		if job.Status == JobSelected && job.Calls == "" {
			names = append(names, job.Name)
		}
	}
	return names
}

// Job is the first job of the selection keyed key, or nil.
func (s Selection) Job(key string) *JobSelection {
	for i := range s.Jobs {
		if s.Jobs[i].Key == key {
			return &s.Jobs[i]
		}
	}
	return nil
}

// Select evaluates the workflow at req.Revision for req.Event: its trigger, its concurrency, and
// each job's condition, matrix, name, concurrency and calls, reading the workflow as data and
// running none of it. A value the record does not hold makes the job that reads it incomplete,
// by name, and the selection with it.
func Select(req Request) Selection {
	sel := Selection{Workflow: req.Workflow, Revision: req.Revision, Jobs: []JobSelection{}, Incomplete: []Gap{}}
	w, err := readWorkflow(req.Files, req.Event.Repository, req.Workflow, req.Revision)
	if err != nil {
		sel.gap(req.Workflow, ReasonUnreadable+": "+err.Error())
		return sel
	}
	sel.Trigger = w.Starts(req.Event.trigger())
	switch {
	case sel.Trigger.Incomplete != "":
		sel.gap(req.Workflow, sel.Trigger.Incomplete)
		return sel
	case !sel.Trigger.Starts:
		sel.Status = StatusNoRun
		return sel
	}
	sel.Status = StatusRun
	wk := &walk{req: &req, sel: &sel, github: req.Event.github()}
	inputs := req.Event.inputs(w)
	if w.Concurrency != nil {
		scope := &Scope{Contexts: map[string]any{"github": wk.github, "inputs": inputs}, Status: Status{NeedsSucceeded: true}}
		group, err := evaluateGroup(w.Concurrency, scope)
		if err != nil {
			sel.gap(req.Workflow+" concurrency", err.Error())
		} else {
			sel.Concurrency = group
		}
	}
	wk.jobs(w, req.Revision, inputs, "", "", nil, Status{}, 0)
	return sel
}

// ChangesOutputs is each output of the workflow's changes job for the event as the jobs that need
// it read it (the step gates of the called test jobs read matched_filters among them), and each
// output it cannot decide, named.
func ChangesOutputs(req Request) (map[string]string, []Gap) {
	sel := Selection{Workflow: req.Workflow, Revision: req.Revision, Jobs: []JobSelection{}, Incomplete: []Gap{}}
	w, err := readWorkflow(req.Files, req.Event.Repository, req.Workflow, req.Revision)
	if err != nil {
		return nil, []Gap{{Subject: req.Workflow, Reason: ReasonUnreadable + ": " + err.Error()}}
	}
	wk := &walk{req: &req, sel: &sel, github: req.Event.github()}
	for _, job := range w.Jobs {
		if !changesJob(job) {
			continue
		}
		scope := &Scope{Contexts: map[string]any{"github": wk.github, "inputs": req.Event.inputs(w), "needs": Strict{}, "matrix": Strict{}},
			Status: Status{NeedsSucceeded: true}}
		lazy, _ := wk.outputs(w, req.Revision, job, scope).(Lazy)
		value, err := lazy()
		if err != nil {
			return nil, []Gap{{Subject: job.Key, Reason: err.Error()}}
		}
		object, _ := value.(map[string]any)
		out := map[string]string{}
		var gaps []Gap
		for _, f := range job.Outputs {
			got, err := object[f.Key].(Lazy)()
			if err != nil {
				gaps = append(gaps, Gap{Subject: job.Key + ".outputs." + f.Key, Reason: err.Error()})
				continue
			}
			out[f.Key] = toString(got)
		}
		return out, gaps
	}
	return nil, []Gap{{Subject: req.Workflow, Reason: "the workflow has no changes job"}}
}

func readWorkflow(files Files, repository, path, revision string) (*Workflow, error) {
	if files == nil {
		return nil, errors.New("no source of workflow files")
	}
	data, err := files.Workflow(repository, path, revision)
	if err != nil {
		return nil, err
	}
	return ParseWorkflow(path, data)
}

func evaluateGroup(c *Concurrency, scope *Scope) (*Group, error) {
	group, err := Text(c.Group, scope)
	if err != nil {
		return nil, err
	}
	cancel := false
	if c.Cancel != "" {
		if cancel, err = Flag(c.Cancel, c.CancelTag, scope); err != nil {
			return nil, err
		}
	}
	return &Group{Group: group, CancelInProgress: cancel}, nil
}

// RunGroup is the concurrency group a recorded run is in by its own workflow: that workflow's
// `concurrency:` at the run's exact proven revision (facts' provenance of the run's attempt),
// evaluated as Select evaluates it, for the run's event as the record holds it (RecordedEvent). It
// answers nil and no error where that workflow declares no group. A run whose revision is not exact,
// whose workflow file at it the input does not hold, or whose group reads a value the record does
// not hold is in no group the record proves, and the error says why.
func RunGroup(repository string, r *raw.CapacityRepository, facts *Facts, run raw.Run) (*Group, error) {
	if facts == nil {
		return nil, fmt.Errorf("the input holds no prepared selection facts of %s", repository)
	}
	i := slices.IndexFunc(facts.Provenance, func(p Provenance) bool { return p.Run == run.ID && p.Attempt == run.Attempt })
	if i < 0 {
		return nil, fmt.Errorf("the selection facts hold no provenance of run %d's attempt %d", run.ID, run.Attempt)
	}
	p := facts.Provenance[i]
	if p.Status != Exact || p.WorkflowRevision == nil {
		return nil, fmt.Errorf("run %d's workflow revision is %s, which names no commit", run.ID, p.Status)
	}
	w, err := readWorkflow(SourceFiles(r.Sources), repository, run.Path, p.WorkflowRevision.Commit)
	if err != nil {
		return nil, err
	}
	if w.Concurrency == nil {
		return nil, nil
	}
	var paths *RunPaths
	for j := range facts.Paths {
		if facts.Paths[j].Run == run.ID {
			paths = &facts.Paths[j]
		}
	}
	ev := RecordedEvent(run, RecordOf(repository, r, nil, nil), p, paths)
	scope := &Scope{Contexts: map[string]any{"github": ev.github(), "inputs": ev.inputs(w)}, Status: Status{NeedsSucceeded: true}}
	return evaluateGroup(w.Concurrency, scope)
}

// walk is one selection's evaluation of its jobs, through the calls they make.
type walk struct {
	req    *Request
	sel    *Selection
	github map[string]any

	// The changes job's model: the filter base its generator step names, the selection-input
	// entry that answers it, and why either is unknown.
	base     string
	baseErr  error
	entry    *Entry
	entryErr error
}

// jobState keeps a job's own result and outputs separate from the ancestor status its
// descendants read. A skipped job retains established failure and cancellation ancestry,
// but its direct needs result remains skipped.
type jobState struct {
	result       string
	outcome      string
	outcomeKnown bool
	outputs      any
	ancestors    Status
}

// ordered is the jobs of w with each after the jobs it needs, otherwise in the file's order.
func ordered(w *Workflow) []*Job {
	placed := map[string]bool{}
	var out []*Job
	for len(out) < len(w.Jobs) {
		progressed := false
		for _, job := range w.Jobs {
			if placed[job.Key] {
				continue
			}
			ready := true
			for _, need := range job.Needs {
				if !placed[need] {
					ready = false
				}
			}
			if ready {
				placed[job.Key] = true
				out = append(out, job)
				progressed = true
			}
		}
		if !progressed {
			for _, job := range w.Jobs {
				if !placed[job.Key] {
					placed[job.Key] = true
					out = append(out, job)
				}
			}
		}
	}
	return out
}

func (wk *walk) jobs(w *Workflow, revision string, inputs any, namePrefix, keyPrefix string, callerNeeds []string, callerStatus Status, depth int) {
	if depth > maxCallDepth {
		wk.sel.gap(w.Path, fmt.Sprintf("reusable workflows call each other more than %d deep", maxCallDepth))
		return
	}
	states := map[string]*jobState{}
	for _, job := range ordered(w) {
		key := keyPrefix + job.Key
		needs := Strict{}
		status := Status{NeedsSucceeded: true, Failed: callerStatus.Failed, Cancelled: callerStatus.Cancelled}
		needKeys := slices.Clone(callerNeeds)
		for _, need := range job.Needs {
			needKeys = append(needKeys, keyPrefix+need)
			state := states[need]
			if state != nil {
				status.Failed = status.Failed || state.ancestors.Failed
				status.Cancelled = status.Cancelled || state.ancestors.Cancelled
			}
			if state == nil || state.result == JobIncomplete && !state.outcomeKnown {
				status.Unknown = fmt.Sprintf("%s needs %s, whose selection is incomplete", key, keyPrefix+need)
				needs[need] = map[string]any{"result": Unheld{What: "the result of " + keyPrefix + need}, "outputs": Unheld{What: "the outputs of " + keyPrefix + need}}
				continue
			}
			result := "success"
			switch {
			case state.result == JobSkipped:
				result = "skipped"
				status.NeedsSucceeded = false
			case state.outcome == "failure":
				result = "failure"
				status.NeedsSucceeded, status.Failed = false, true
			case state.outcome == "cancelled":
				result = "cancelled"
				status.NeedsSucceeded = false
			}
			needs[need] = map[string]any{"result": result, "outputs": state.outputs}
		}
		scope := &Scope{Contexts: map[string]any{"github": wk.github, "inputs": inputs, "needs": needs, "matrix": Strict{}}, Status: status}
		state := &jobState{ancestors: Status{Failed: status.Failed, Cancelled: status.Cancelled}}
		states[job.Key] = state
		base := JobSelection{Key: key, Name: namePrefix + job.Key, Workflow: w.Path, Revision: revision, Needs: needKeys}
		run, uncertain, err := wk.condition(key, job.If, scope)
		if !uncertain {
			state.ancestors.Cancelled = scope.Status.Cancelled
		}
		if err != nil {
			state.result = JobIncomplete
			base.Status, base.Reason = JobIncomplete, err.Error()
			wk.sel.Jobs = append(wk.sel.Jobs, base)
			wk.sel.gap(key, err.Error())
			continue
		}
		if !run {
			state.result, state.outputs = JobSkipped, map[string]any{}
			base.Status = JobSkipped
			if job.Name != "" && !mentionsMatrix(job.Name) {
				if name, err := Text(job.Name, scope); err == nil {
					base.Name = namePrefix + name
				}
			}
			wk.sel.Jobs = append(wk.sel.Jobs, base)
			continue
		}
		state.result = JobSelected
		state.outputs = wk.outputs(w, revision, job, scope)
		legs, recorded, err := wk.legs(w, job)
		if err != nil {
			state.result = JobIncomplete
			base.Status, base.Reason = JobIncomplete, err.Error()
			wk.sel.Jobs = append(wk.sel.Jobs, base)
			wk.sel.gap(key, err.Error())
			continue
		}
		before := len(wk.sel.Jobs)
		if recorded != nil {
			for _, name := range recorded.Names {
				leg := base
				leg.Name, leg.Status, leg.RecordedRun = namePrefix+name, JobSelected, recorded.Run
				wk.sel.Jobs = append(wk.sel.Jobs, leg)
			}
		} else {
			for _, values := range legs {
				wk.leg(w, revision, job, scope, base, values, namePrefix, key, needKeys, depth)
			}
		}
		state.outcome, state.outcomeKnown = wk.outcome(wk.sel.Jobs[before:], &state.ancestors)
		if uncertain {
			state.result = JobIncomplete
			if !state.outcomeKnown {
				state.outputs = Unheld{What: "the outputs of " + key + ", whose condition is incomplete"}
			}
			for i := before; i < len(wk.sel.Jobs); i++ {
				selected := &wk.sel.Jobs[i]
				if selected.Status == JobSelected {
					selected.Status, selected.Reason = JobIncomplete, ReasonCancellationOrderUnknown
				}
			}
			wk.sel.Incomplete = append(wk.sel.Incomplete, Gap{Subject: key, Reason: ReasonCancellationOrderUnknown, Missing: cancellationOrderEvidence})
			wk.sel.Status = StatusIncomplete
		}
	}
}

// condition keeps a cancellation-dependent decision incomplete unless an ancestor establishes
// cancellation. The selected branch supplies possible job names, never an exact selection.
func (wk *walk) condition(key, text string, scope *Scope) (run, uncertain bool, err error) {
	var cancelled, known bool
	if len(wk.req.CancellationAt) != 0 {
		cancelled, known = wk.req.CancellationAt[wk.req.Workflow+":"+key]
	}
	if known {
		if scope.Status.Cancelled && !cancelled {
			return false, false, &ReadError{text, "cancellation_evidence_inconsistent: known-before state contradicts an established ancestor"}
		}
		scope.Status.Cancelled = cancelled
	}
	run, err = Condition(text, scope, true)
	if err != nil || known || !wk.req.Cancelled || scope.Status.Cancelled {
		return run, false, err
	}
	after := *scope
	after.Status.Cancelled = true
	afterRun, err := Condition(text, &after, true)
	if err != nil || run == afterRun {
		return run, false, err
	}
	if afterRun {
		scope.Status.Cancelled = true
	}
	return true, true, nil
}

// outcome reads recorded conclusions even when cancellation ordering leaves selection unknown.
// Its boolean says whether an actual outcome was observed, not whether selection was reproduced.
// Failure takes precedence over cancellation for the direct result and remains in ancestor status.
func (wk *walk) outcome(jobs []JobSelection, ancestors *Status) (string, bool) {
	outcome, known := "success", false
	for _, job := range jobs {
		if job.Calls != "" || job.Status != JobSelected && job.Reason != ReasonCancellationOrderUnknown {
			continue
		}
		result, held := wk.req.Results[job.Name]
		known = known || held && result != "skipped"
		switch result {
		case "failure", "timed_out", "startup_failure":
			outcome, ancestors.Failed = "failure", true
		case "cancelled":
			if outcome != "failure" {
				outcome = "cancelled"
			}
		}
	}
	return outcome, known
}

// leg selects one matrix leg of a job that runs: its name, and either the called workflow's jobs
// under that name or the job itself with its concurrency.
func (wk *walk) leg(w *Workflow, revision string, job *Job, scope *Scope, base JobSelection, values []MatrixValue, namePrefix, key string, needKeys []string, depth int) {
	matrix := Strict{}
	for _, v := range values {
		matrix[v.Key] = v.Value
	}
	contexts := map[string]any{}
	for name, value := range scope.Contexts {
		contexts[name] = value
	}
	contexts["matrix"] = matrix
	legScope := &Scope{Contexts: contexts, Status: scope.Status}
	selected := base
	selected.Matrix = values
	selected.Status = JobSelected
	name, err := jobName(job, legScope, values)
	if err != nil {
		selected.Status, selected.Reason = JobIncomplete, err.Error()
		wk.sel.Jobs = append(wk.sel.Jobs, selected)
		wk.sel.gap(key, err.Error())
		return
	}
	selected.Name = namePrefix + name
	if job.Uses != "" {
		repository, path, calledRevision, err := wk.called(job.Uses, revision)
		if err != nil {
			selected.Status, selected.Reason = JobIncomplete, err.Error()
			wk.sel.Jobs = append(wk.sel.Jobs, selected)
			wk.sel.gap(key, err.Error())
			return
		}
		callee, err := readWorkflow(wk.req.Files, repository, path, calledRevision)
		if err != nil {
			reason := ReasonUnreadable + ": " + err.Error()
			selected.Status, selected.Reason = JobIncomplete, reason
			wk.sel.Jobs = append(wk.sel.Jobs, selected)
			wk.sel.gap(key, reason)
			return
		}
		selected.Calls = path
		wk.sel.Jobs = append(wk.sel.Jobs, selected)
		wk.jobs(callee, calledRevision, calleeInputs(callee, job, legScope), selected.Name+" / ", key+"/", needKeys, scope.Status, depth+1)
		return
	}
	if job.Concurrency != nil {
		group, err := evaluateGroup(job.Concurrency, legScope)
		if err != nil {
			selected.Status, selected.Reason = JobIncomplete, err.Error()
			wk.sel.Jobs = append(wk.sel.Jobs, selected)
			wk.sel.gap(key+" concurrency", err.Error())
			return
		}
		selected.Concurrency = group
	}
	wk.sel.Jobs = append(wk.sel.Jobs, selected)
}

// called is the repository, path and revision of the file a job's `uses:` calls: a local file at
// the revision its referenced-workflows entry names, else the caller's own (GitHub runs a local
// call from the caller's commit), and another repository's file at its entry's commit.
func (wk *walk) called(uses, revision string) (string, string, string, error) {
	repository := wk.req.Event.Repository
	if path := localCall(uses); path != "" {
		for _, ref := range wk.req.Referenced {
			if ref.Path == repository+"/"+path+"@"+ref.SHA || strings.HasPrefix(ref.Path, repository+"/"+path+"@") {
				return repository, path, ref.SHA, nil
			}
		}
		return repository, path, revision, nil
	}
	match := remoteCall.FindStringSubmatch(uses)
	if match == nil {
		return "", "", "", fmt.Errorf("the call %q names no workflow file", uses)
	}
	for _, ref := range wk.req.Referenced {
		if strings.HasPrefix(ref.Path, match[1]+"/"+match[2]+"@") {
			return match[1], match[2], ref.SHA, nil
		}
	}
	return "", "", "", fmt.Errorf("%s: the run's referenced workflows name no commit of the called file", uses)
}

// calleeInputs is a called workflow's inputs: each its caller gives, read from the caller's
// `with:` when first read, each other its default, and the rest empty of their type.
func calleeInputs(callee *Workflow, job *Job, scope *Scope) Strict {
	given := map[string]Field{}
	for _, f := range job.With {
		given[f.Key] = f
	}
	out := Strict{}
	for _, in := range callee.Calls {
		f, held := given[in.Name]
		switch {
		case held:
			out[in.Name] = Memo(func() (any, error) {
				value, err := fieldValue(f, scope)
				if err != nil {
					return nil, err
				}
				return typedInput(in.Type, value), nil
			})
		case in.HasDefault:
			if text, isText := in.Default.(string); isText && strings.Contains(text, "${{") {
				out[in.Name] = Memo(func() (any, error) {
					value, err := Evaluate(text, scope)
					if err != nil {
						return nil, err
					}
					return typedInput(in.Type, value), nil
				})
				continue
			}
			out[in.Name] = typedInput(in.Type, in.Default)
		default:
			out[in.Name] = typedInput(in.Type, nil)
		}
	}
	return out
}

var matrixMention = regexp.MustCompile(`\$\{\{[^}]*\bmatrix\b`)

func mentionsMatrix(text string) bool { return matrixMention.MatchString(text) }

// jobName is a job's check name for one leg: its `name:` rendered, or its key, followed where the
// name reads no matrix value by the leg's values in axis order, as GitHub names a leg.
func jobName(job *Job, scope *Scope, leg []MatrixValue) (string, error) {
	name := job.Key
	if job.Name != "" {
		rendered, err := Text(job.Name, scope)
		if err != nil {
			return "", err
		}
		name = rendered
		if mentionsMatrix(job.Name) {
			return name, nil
		}
	}
	if len(leg) == 0 {
		return name, nil
	}
	values := make([]string, len(leg))
	for i, v := range leg {
		values[i] = legText(v.Value)
	}
	return name + " (" + strings.Join(values, ", ") + ")", nil
}

func legText(value any) string {
	switch value.(type) {
	case map[string]any, []any:
		encoded, err := json.Marshal(value)
		if err == nil {
			return string(encoded)
		}
	}
	return toString(value)
}

// outputs is a selected job's outputs as a job that needs it reads them: the changes job's from
// its modeled steps, and another job's from a recorded run of it at this revision for an event
// of this kind, or none the record holds.
func (wk *walk) outputs(w *Workflow, revision string, job *Job, scope *Scope) any {
	if changesJob(job) {
		return Memo(func() (any, error) {
			steps := wk.modelSteps(job, scope)
			contexts := map[string]any{}
			for name, value := range scope.Contexts {
				contexts[name] = value
			}
			contexts["steps"] = steps
			stepScope := &Scope{Contexts: contexts, Status: scope.Status}
			out := map[string]any{}
			for _, f := range job.Outputs {
				out[f.Key] = Memo(func() (any, error) { return Text(f.Text, stepScope) })
			}
			return out, nil
		})
	}
	recorded, held := wk.req.Outputs[OutputKey{Workflow: w.Path, Revision: revision, Job: job.Key, Event: wk.req.Event.Name}]
	if !held {
		return Unheld{What: fmt.Sprintf("the outputs of %s, which its own steps set and no recorded run of it at %s gives", job.Key, revision)}
	}
	out := map[string]any{}
	for name, value := range recorded {
		out[name] = value
	}
	return out
}
