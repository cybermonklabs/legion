package jobs

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// Binding is what binds a simulated capacity run's job model to its recorded inputs: the mode, the
// capacity input, its event-source manifest (`capacity sources`), the selection document of the
// run's workload (`capacity select`: historical, or the candidate's final head), the arrival copies,
// the declared pools, the span [From, End), and whether the run plays the manifest's multiplicity,
// under which a class whose dependence on the arrivals is not known plays its explicit bound, or the
// recorded load, under which it plays its recorded runs once.
type Binding struct {
	Mode         sim.CapacityMode
	Inputs       capacity.Inputs
	Sources      capacity.EventSources
	Document     selection.Document
	Arrivals     []sim.CapacityArrival
	Pools        []Pool
	From, End    time.Time
	Multiplicity bool
}

// Bound is a binding's job model inputs (Config): the runs each group's merge_group event starts,
// the runs each merge's push to the base starts, the events apart from every group, the pools with
// each carried-in job's recorded occupancy, and each fact the binding lacked, which makes the run
// incomplete.
type Bound struct {
	Runs      func(sim.JobGroup) ([]Run, error)
	Merged    func(sim.JobGroup) ([]Run, error)
	Triggered []Trigger
	Pools     []Pool
	Gaps      []string
}

// delivery is one event GitHub delivered, the runs it made: its event, head commit and branch, and
// the second they were made in, as the selection document keys an event.
type delivery struct {
	event, head, branch string
	created             time.Time
}

func deliveryOf(run raw.Run) delivery {
	return delivery{run.Event, run.HeadSHA, run.HeadBranch, run.Created.Truncate(time.Second)}
}

// binder is a binding as it reads its inputs: each repository's recorded runs by id, the selection
// document's runs by id (historical) and its events by delivery, each workflow file parsed once,
// and each fact it lacked.
type binder struct {
	b         Binding
	runs      map[string]map[int64]raw.Run
	checked   map[string]map[int64]selection.RunSelection
	events    map[string]map[delivery]*selection.EventSelection
	workflows map[string]*selection.Workflow
	gaps      []string
}

// Bind binds b. In simulated historical mode each run of an event comes from the recorded run of
// the event, checked against its proven workflow revision as the selection document holds it: a
// group's merge_group event takes the recorded runs of its source's group of the same ordinal
// (selection.GroupCounterpart), a merge's push takes the push runs of its source's merge commit
// (selection.MergeCounterpart), and a run's completion starts the workflow_run runs the record
// shows its parent making (selection.ChainCounterpart), once. In candidate mode each such event
// takes the final head's selection of the same delivery. The event sources play as the manifest
// classifies them: a copy's pull-request events at their recorded offsets from the copy's arrival,
// each a pr_event; a schedule at its recorded time, and in candidate mode at each calendar time
// of the final head's crons in the span; an independent push at its recorded time; a class whose
// dependence on the arrivals is not known at its recorded runs, or, at the manifest's
// multiplicity, as many times each as its explicit bound counts, each at its recorded time; and
// a run carried in from before the span as its jobs' recorded occupancy of the pool. A run whose
// workflow would not start it at its proven revision is no run; one whose jobs the document does
// not select is a run whose jobs have no attempt; each such fact is named among the gaps.
func (b Binding) Bind() (Bound, error) {
	if b.Mode != sim.ModeSimulatedHistorical && b.Mode != sim.ModeCandidate {
		return Bound{}, fmt.Errorf("the binding is of the simulated modes, not %q", b.Mode)
	}
	candidate := b.Mode == sim.ModeCandidate
	if candidate == (b.Document.Workload == selection.WorkloadHistorical) {
		return Bound{}, fmt.Errorf("a %s run reads the selection document of its own workload, and the document is of %q", b.Mode, b.Document.Workload)
	}
	k := &binder{b: b, runs: map[string]map[int64]raw.Run{}, checked: map[string]map[int64]selection.RunSelection{},
		events: map[string]map[delivery]*selection.EventSelection{}, workflows: map[string]*selection.Workflow{}}
	for repo, r := range b.Inputs.Repositories {
		k.runs[repo] = map[int64]raw.Run{}
		for _, run := range r.Runs {
			k.runs[repo][run.ID] = run
		}
	}
	for i := range b.Document.Events {
		event := &b.Document.Events[i]
		if k.events[event.Repository] == nil {
			k.events[event.Repository] = map[delivery]*selection.EventSelection{}
			k.checked[event.Repository] = map[int64]selection.RunSelection{}
		}
		k.events[event.Repository][delivery{event.Event, event.HeadSHA, event.HeadBranch, event.Created.Truncate(time.Second)}] = event
		for _, run := range event.Runs {
			k.checked[event.Repository][run.Run] = run
		}
	}
	bound := Bound{Pools: slices.Clone(b.Pools)}
	for i := range bound.Pools {
		bound.Pools[i].Occupied = slices.Clone(bound.Pools[i].Occupied)
	}
	k.triggers(&bound)
	bound.Runs, bound.Merged = k.groupRuns(), k.mergeRuns()
	bound.Gaps = k.gaps
	return bound, nil
}

func (k *binder) gap(format string, args ...any) {
	k.gaps = append(k.gaps, fmt.Sprintf(format, args...))
}

// triggers puts each event source's events on the bound (Bind).
func (k *binder) triggers(bound *Bound) {
	copies := map[string][]sim.CapacityArrival{}
	for _, arrival := range k.b.Arrivals {
		key := arrival.Repo + "#" + strconv.Itoa(arrival.PullRequest)
		copies[key] = append(copies[key], arrival)
	}
	copied := map[string]bool{}
	for _, src := range k.b.Sources.Sources {
		repo := src.RuleParameters.Repository
		kind := ""
		if src.SourceKind != nil {
			kind = *src.SourceKind
		}
		switch {
		case kind == capacity.SourceQueue || src.ScalingRule == capacity.ScaleSimulatedQueue || src.ScalingRule == capacity.ScaleParentCompletion:
			// The simulated queue makes these events, and a chain's parent's replayed completion; a
			// queue settings change and a jump the run reads from the window itself.
		case src.ScalingRule == capacity.ScaleArrivalCopy:
			for _, ev := range src.RuleParameters.Copies {
				run, held := k.run(repo, ev.RunID)
				if !held {
					continue
				}
				for _, arrival := range copies[ev.PullRequest] {
					at := arrival.ReadyAt.Add(time.Duration(ev.OffsetNS))
					if !at.Before(k.b.End) {
						continue
					}
					key := arrival.ID + "|" + fmt.Sprint(deliveryOf(run))
					if k.b.Mode == sim.ModeCandidate && copied[key] {
						continue
					}
					copied[key] = true
					bound.Triggered = append(bound.Triggered, Trigger{At: at, RecordedAt: run.Created, Repo: repo, Copy: arrival.ID,
						ID: "pr_event:" + arrival.ID + "/" + ev.RunID,
						Event: &sim.PRRecord{SourcePR: ev.PullRequest, Event: run.Event, Action: k.action(repo, run), SourceHead: run.HeadSHA,
							Rule: src.SourceID, SourceRun: run.ID},
						Runs: k.plans(repo, run, map[int64]bool{})})
				}
			}
		case kind == capacity.SourceCarryIn:
			k.carryIn(bound, src)
		case kind == capacity.SourceSchedule && k.b.Mode == sim.ModeCandidate:
			k.schedule(bound, src)
		default:
			times := 1
			if src.ScalingRule == capacity.ScaleExplicitBound || src.SourceKind == nil {
				if src.SourceKind == nil {
					k.gap("event source %s: no rule knows its event, so it plays as its bound", src.SourceID)
				}
				if k.b.Multiplicity && src.RuleParameters.Bound != nil && src.RecordedCount > 0 {
					times = (src.RuleParameters.Bound.Value + src.RecordedCount - 1) / src.RecordedCount
				}
			}
			for _, id := range src.SourceEventIDs {
				run, held := k.run(repo, id)
				if !held || run.Created.Before(k.b.From) || !run.Created.Before(k.b.End) {
					continue
				}
				plans := k.plans(repo, run, map[int64]bool{})
				for i := range times {
					bound.Triggered = append(bound.Triggered, Trigger{At: run.Created, RecordedAt: run.Created, Repo: repo,
						ID: "source:" + id + "#" + strconv.Itoa(i+1), Runs: plans})
				}
			}
		}
	}
	slices.SortStableFunc(bound.Triggered, func(a, b Trigger) int { return cmp.Or(a.At.Compare(b.At), strings.Compare(a.ID, b.ID)) })
}

// schedule puts a schedule class's runs on the bound in candidate mode: at each calendar moment in
// the span of each cron the final head's workflow holds for it, each with the final head's
// selection of the class's recorded schedule delivery nearest before it (the first one where none
// is before it), which a schedule's selection reads nothing of the moment to give.
func (k *binder) schedule(bound *Bound, src capacity.EventSource) {
	repo := src.RuleParameters.Repository
	var crons []string
	for _, trigger := range src.RuleParameters.Triggers {
		if trigger.Candidate && trigger.Status == capacity.TriggerHeld {
			crons = trigger.Crons
		}
	}
	var recorded []raw.Run
	for _, id := range src.SourceEventIDs {
		if run, held := k.run(repo, id); held {
			recorded = append(recorded, run)
		}
	}
	if len(recorded) == 0 {
		k.gap("event source %s: no recorded schedule delivery gives the final head's selection of its runs", src.SourceID)
		return
	}
	for _, cron := range crons {
		times, err := capacity.CronTimes(cron, k.b.From, k.b.End)
		if err != nil {
			k.gap("event source %s: %v", src.SourceID, err)
			continue
		}
		for _, at := range times {
			from := recorded[0]
			for _, run := range recorded {
				if !run.Created.After(at) {
					from = run
				}
			}
			bound.Triggered = append(bound.Triggered, Trigger{At: at, Repo: repo, ID: "schedule:" + src.SourceID + "@" + at.Format(time.RFC3339),
				Runs: k.plans(repo, from, map[int64]bool{})})
		}
	}
}

// carryIn puts each job of a run carried in from before the span that took a runner and still
// held it at the span's start on its pool, as recorded occupancy to its recorded end: the record's
// state at the start, which no arrival changes.
func (k *binder) carryIn(bound *Bound, src capacity.EventSource) {
	repo := src.RuleParameters.Repository
	var decls []capacity.PoolDeclaration
	for _, p := range bound.Pools {
		decls = append(decls, p.PoolDeclaration)
	}
	r := k.b.Inputs.Repositories[repo]
	for _, id := range src.SourceEventIDs {
		run, held := k.run(repo, id)
		if !held || r == nil {
			continue
		}
		for _, job := range r.Jobs[run.ID] {
			if !job.Ran() || job.Started == nil || job.Completed == nil || !job.Completed.After(k.b.From) || !job.Completed.After(*job.Started) || len(job.Labels) == 0 {
				continue
			}
			decision := capacity.PoolDecisionFor(decls, repo, job.Labels[0])
			at := slices.IndexFunc(bound.Pools, func(p Pool) bool { return p.PoolID == decision.PoolID })
			if decision.Kind == capacity.PoolIncomplete || at < 0 {
				k.gap("the carried-in job %d of %s's run %d: %s", job.ID, repo, run.ID, cmp.Or(decision.Reason, "no declared pool takes it"))
				continue
			}
			bound.Pools[at].Occupied = append(bound.Pools[at].Occupied, Occupied{Repository: repo, RunID: run.ID, RunAttempt: job.Attempt,
				JobID: job.ID, Name: job.Name, Outcome: conclusionOf(job), Start: *job.Started, End: *job.Completed})
		}
	}
}

// groupRuns is the runs each group's merge_group event starts: those of its copy's source's
// recorded group of the same ordinal among the copy's groups, the first group of a copy taking its
// source's first. A group whose source had fewer recorded groups has no counterpart, and its own
// tree's selection is no input of this run, so it starts no run and the error names it.
func (k *binder) groupRuns() func(sim.JobGroup) ([]Run, error) {
	ordinals := map[string]int{}
	return func(g sim.JobGroup) ([]Run, error) {
		ordinals[g.Copy]++
		pull, err := k.sourceOf(g.Copy)
		if err != nil {
			return nil, err
		}
		r := k.b.Inputs.Repositories[g.Repo]
		if r == nil {
			return nil, fmt.Errorf("the capacity input holds no record of %s", g.Repo)
		}
		counterpart, held := selection.GroupCounterpart(r.Runs, pull, ordinals[g.Copy])
		if !held {
			return nil, fmt.Errorf("its source %s#%d has no recorded merge group of ordinal %d, and the event's own tree is not prepared, so its runs are not known",
				g.Repo, pull, ordinals[g.Copy])
		}
		return k.plansOf(g.Repo, counterpart.Runs), nil
	}
}

// mergeRuns is the runs the push to the base after a group's merge starts: the push runs of its
// copy's source's merge commit on the base branch. A source that never merged in the record has no
// such counterpart, which the error names.
func (k *binder) mergeRuns() func(sim.JobGroup) ([]Run, error) {
	return func(g sim.JobGroup) ([]Run, error) {
		pull, err := k.sourceOf(g.Copy)
		if err != nil {
			return nil, err
		}
		r := k.b.Inputs.Repositories[g.Repo]
		if r == nil {
			return nil, fmt.Errorf("the capacity input holds no record of %s", g.Repo)
		}
		source, held := r.Pulls[pull]
		if !held || source.MergeCommit == "" {
			return nil, fmt.Errorf("its source %s#%d holds no recorded merge commit, so the push of its merge has no counterpart", g.Repo, pull)
		}
		return k.plansOf(g.Repo, selection.MergeCounterpart(r.Runs, cmp.Or(r.DefaultBranch, "main"), source.MergeCommit)), nil
	}
}

// sourceOf is the number of the pull request a copy copies.
func (k *binder) sourceOf(copyID string) (int, error) {
	for _, arrival := range k.b.Arrivals {
		if arrival.ID == copyID {
			return arrival.PullRequest, nil
		}
	}
	return 0, fmt.Errorf("no arrival copy is %s", copyID)
}

// run is the recorded run of repo whose id is the decimal id.
func (k *binder) run(repo, id string) (raw.Run, bool) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		k.gap("%s: the event %q is no run id", repo, id)
		return raw.Run{}, false
	}
	run, held := k.runs[repo][n]
	if !held {
		k.gap("%s: the capacity input holds no run %d the event-source manifest names", repo, n)
	}
	return run, held
}

// plansOf is the runs of several recorded runs, each delivery's once in candidate mode, where a
// delivery's runs are the final head's selection of it.
func (k *binder) plansOf(repo string, runs []raw.Run) []Run {
	var plans []Run
	seen := map[delivery]bool{}
	for _, run := range runs {
		if k.b.Mode == sim.ModeCandidate {
			if seen[deliveryOf(run)] {
				continue
			}
			seen[deliveryOf(run)] = true
		}
		plans = append(plans, k.plans(repo, run, map[int64]bool{})...)
	}
	return plans
}

// plans is the runs that the recorded run's event starts in the run's mode, each with the runs its
// completion starts (chained). In simulated historical mode it is the recorded run itself, checked
// against its proven workflow revision: its jobs are the document's selection of it where that is
// complete and proven, and else it is a run whose jobs have no attempt, with why; a run its
// workflow would not start there is no run. In candidate mode it is each run the final head's
// selection of the delivery starts.
func (k *binder) plans(repo string, recorded raw.Run, seen map[int64]bool) []Run {
	seen[recorded.ID] = true
	var plans []Run
	if k.b.Mode == sim.ModeCandidate {
		event := k.events[repo][deliveryOf(recorded)]
		if event == nil {
			k.gap("%s: the final head's selection document holds no selection of the delivery of run %d", repo, recorded.ID)
			return nil
		}
		for _, rs := range event.Runs {
			if plan, held := k.plan(repo, rs, recorded, k.b.Document.Workload); held {
				plans = append(plans, plan)
			}
		}
	} else {
		rs, held := k.checked[repo][recorded.ID]
		if !held {
			k.gap("%s run %d: the selection document holds no check of it", repo, recorded.ID)
			return []Run{unselected(recorded.Path, recorded.HeadSHA, "", recorded, "the selection document holds no check of it")}
		}
		revision := recorded.HeadSHA
		if p := rs.Provenance; p != nil && p.WorkflowRevision != nil {
			revision = p.WorkflowRevision.Commit
		}
		if rs.Selection != nil {
			revision = rs.Selection.Revision
		}
		if plan, held := k.plan(repo, rs, recorded, revision); held {
			plans = append(plans, plan)
		}
	}
	r := k.b.Inputs.Repositories[repo]
	for i := range plans {
		if r == nil {
			break
		}
		for _, child := range selection.ChainCounterpart(r.Runs, recorded) {
			if seen[child.ID] {
				continue
			}
			plans[i].Chained = append(plans[i].Chained, k.plans(repo, child, seen)...)
		}
	}
	return plans
}

// plan is the run rs, a run of the recorded run's delivery at revision, gives, and false where its
// workflow does not start it there. A run that follows the recorded run as its template keeps the
// record's attempt, its proven workflow revision and its proof's status as its source evidence
// (withTemplate).
func (k *binder) plan(repo string, rs selection.RunSelection, recorded raw.Run, revision string) (Run, bool) {
	workflow := cmp.Or(rs.Workflow, recorded.Path)
	status := selection.Exact
	if k.b.Mode == sim.ModeSimulatedHistorical {
		status, revision = selection.Incomplete, ""
		if p := rs.Provenance; p != nil {
			if p.Status == selection.Exact && p.WorkflowRevision != nil {
				status, revision = selection.Exact, p.WorkflowRevision.Commit
			} else if facts := k.b.Inputs.Selection[repo]; facts != nil {
				if workload, err := selection.WorkloadFor(string(k.b.Mode), *p, facts.SimulatedWorkloads); err == nil {
					status, revision = workload.RevisionStatus, workload.Commit
				}
			}
		}
	}
	subject := fmt.Sprintf("%s %s of run %d's delivery", repo, workflow, recorded.ID)
	switch {
	case rs.Status == selection.StatusFault || rs.Status == selection.StatusNoRun:
		k.gap("%s: its workflow at %s would not start it: %s", subject, revision, rs.Reason)
		return Run{}, false
	case rs.Status != selection.StatusRun || rs.Selection == nil || status != selection.Exact:
		reason := cmp.Or(rs.Reason, "the document holds no complete selection of its jobs at an exact revision")
		k.gap("%s: its jobs have no attempt: %s", subject, reason)
		return withTemplate(unselected(workflow, revision, status, recorded, reason), recorded, rs), true
	}
	workflows, err := k.workflowsOf(repo, *rs.Selection)
	if err == nil {
		var plan Run
		plan, err = PlanRun(*rs.Selection, status, recorded.Event, sourceRun(k.b.Mode, recorded), workflows)
		if err == nil {
			return withTemplate(plan, recorded, rs), true
		}
	}
	k.gap("%s: its jobs have no attempt: %v", subject, err)
	return withTemplate(unselected(workflow, revision, status, recorded, err.Error()), recorded, rs), true
}

// withTemplate keeps a recorded run's own revision evidence separate from the simulated run's
// selected workload commit. A non-exact proof names no commit.
func withTemplate(plan Run, recorded raw.Run, rs selection.RunSelection) Run {
	if plan.SourceRun == 0 {
		return plan
	}
	plan.SourceAttempt = recorded.Attempt
	if rs.Provenance != nil {
		template := selection.TemplateOf(*rs.Provenance)
		plan.TemplateRevision, plan.TemplateStatus, plan.TemplateProof = template.Revision, template.Status, template.Proof
	} else {
		plan.TemplateStatus = selection.Incomplete
	}
	return plan
}

// sourceRun is the recorded run whose template a simulated run follows: the recorded run itself in
// simulated historical mode, none in candidate mode, whose run no record holds.
func sourceRun(mode sim.CapacityMode, recorded raw.Run) int64 {
	if mode == sim.ModeCandidate {
		return 0
	}
	return recorded.ID
}

// unselected is a run whose jobs the document does not select: one job of no attempt, named with
// why, so the run is created, as the event made it, and never completes.
func unselected(workflow, revision, status string, recorded raw.Run, reason string) Run {
	return Run{Workflow: workflow, Revision: revision, RevisionStatus: cmp.Or(status, selection.Incomplete), Event: recorded.Event, SourceRun: recorded.ID,
		Jobs: []Job{{JobSelection: selection.JobSelection{Key: "(jobs not selected)", Name: "(jobs not selected)", Workflow: workflow,
			Revision: revision, Status: selection.JobIncomplete, Reason: reason}}}}
}

// workflowsOf is each workflow file a job of sel is of, parsed from the capacity input's sources at
// sel's revision.
func (k *binder) workflowsOf(repo string, sel selection.Selection) (map[string]*selection.Workflow, error) {
	r := k.b.Inputs.Repositories[repo]
	if r == nil {
		return nil, fmt.Errorf("the capacity input holds no record of %s", repo)
	}
	out := map[string]*selection.Workflow{}
	for _, job := range sel.Jobs {
		if out[job.Workflow] != nil {
			continue
		}
		revision := cmp.Or(job.Revision, sel.Revision)
		key := repo + "\x00" + revision + "\x00" + job.Workflow
		w := k.workflows[key]
		if w == nil {
			data, err := selection.SourceFiles(r.Sources).Workflow(repo, job.Workflow, revision)
			if err != nil {
				return nil, err
			}
			if w, err = selection.ParseWorkflow(job.Workflow, data); err != nil {
				return nil, err
			}
			k.workflows[key] = w
		}
		out[job.Workflow] = w
	}
	return out, nil
}

// action is the activity type the record gives a recorded pull-request event (selection
// .RecordedEvent): synchronize for a head push, opened, labeled, submitted and the rest; "" where
// the record gives none, and for an event of no pull request.
func (k *binder) action(repo string, run raw.Run) string {
	r := k.b.Inputs.Repositories[repo]
	if r == nil || !strings.HasPrefix(run.Event, "pull_request") {
		return ""
	}
	return selection.RecordedEvent(run, selection.RecordOf(repo, r, nil, nil), selection.Provenance{}, nil).Action
}

// ArrivalsOf is the arrival copies of an arrival manifest a capacity run plays, in the manifest's
// arrival order: every copy at the manifest's multiplicity (all), and the first copy of each
// source alone at the recorded load, multiplicity one.
func ArrivalsOf(m capacity.Manifest, all bool) []sim.CapacityArrival {
	var out []sim.CapacityArrival
	for _, c := range m.Copies() {
		if !all && c.Ordinal != 1 {
			continue
		}
		out = append(out, sim.CapacityArrival{ID: c.ID, Repo: c.Source.Repository, PullRequest: c.Source.Number, Head: c.Source.Head, ReadyAt: c.Source.ReadyAt})
	}
	return out
}

// CoverageOf is the span each competing repository's recorded occupancy of each pool of policy
// covers, which the run's boundary reads over the whole execution span (sim.CompetitorCoverage):
// the span its runs and jobs were read for, none where they were not collected.
func CoverageOf(policy capacity.RunnerPolicy) []sim.CompetitorCoverage {
	var out []sim.CompetitorCoverage
	for _, p := range policy.Pools {
		for _, o := range p.CompetingOccupancy {
			coverage := sim.CompetitorCoverage{Competitor: o.Repository + " in " + p.PoolID, Kind: sim.CompetitorOccupancy}
			if o.Status == capacity.OccupancyCovered && o.From != nil && o.End != nil {
				coverage.From, coverage.End = *o.From, *o.End
			}
			out = append(out, coverage)
		}
	}
	return out
}
