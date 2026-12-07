package jobs

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
)

// Run is one workflow run an event starts: a group's merge_group event, a copy's own event or an
// event source's (Trigger), the push to the base after a group's merge, or its parent's completion.
// It holds the workflow's path, the revision the run's mode chose for it and that revision's status
// (selection.WorkloadFor), the event's name, the recorded run whose template it follows (0 for
// none) with that run's attempt and the revision and status of its proof as the record gives them,
// which stay its source evidence, each job its selection at that revision gives it, in the
// selection's order, the concurrency group its workflow puts it in (nil for none), which the model
// runs GitHub's rule on, and the workflow_run runs its completion starts, once.
type Run struct {
	Workflow         string
	Revision         string
	RevisionStatus   string
	Event            string
	SourceRun        int64
	SourceAttempt    int
	TemplateRevision string
	TemplateStatus   string
	TemplateProof    *selection.Proof
	Jobs             []Job
	Concurrency      *selection.Group
	Chained          []Run
}

// Job is one job of a run's selection, with the two facts of its steps the model plays: the check
// its last step posts failing early, where it does, and the name of its state-dependent wait step
// (capacity.WaitSteps) at the run's revision, "" for a job with none. A job that calls a workflow
// (JobSelection.Calls) has no check of its own, and its called jobs follow it.
type Job struct {
	selection.JobSelection
	EarlyPost *EarlyPost
	WaitStep  string
}

// EarlyPost is a job's last step that posts a failing required check the moment the job's own
// result fails or is cancelled, while the job's group is the front of its queue: the check's
// context, and the name of the step at the run's revision.
type EarlyPost struct {
	Context string
	Step    string
}

// The early post of the recorded workflows: the composite action every job of ci.yaml but
// `changes` and the exempt ones, and the job of each workflow ci.yaml calls, runs as its last step
// (capacity.CheckPostAction), which posts a failing ci-ok on a merge-group run of the group at the
// front of the queue.
const earlyPostContext = "ci-ok"

// PlanRun is the run sel gives for event, in the concurrency group sel evaluated, each of its jobs
// with the early post and the wait step its definition holds: workflows holds the parsed file of
// each workflow a job of sel is of (JobSelection.Workflow), the run's own and each it calls, at the
// revision sel read them. A job of sel whose definition workflows does not hold is an error, which
// names it.
func PlanRun(sel selection.Selection, status, event string, sourceRun int64, workflows map[string]*selection.Workflow) (Run, error) {
	run := Run{Workflow: sel.Workflow, Revision: sel.Revision, RevisionStatus: status, Event: event, SourceRun: sourceRun, Concurrency: sel.Concurrency}
	for _, job := range sel.Jobs {
		key := lastKey(job.Key)
		w := workflows[job.Workflow]
		if w == nil || w.Job(key) == nil {
			return Run{}, fmt.Errorf("the job %s of %s has no definition among the workflows given", job.Key, sel.Workflow)
		}
		def := w.Job(key)
		planned := Job{JobSelection: job}
		if n := len(def.Steps); n > 0 && def.Steps[n-1].Uses == capacity.CheckPostAction {
			planned.EarlyPost = &EarlyPost{Context: earlyPostContext, Step: def.Steps[n-1].Name}
		}
		for _, step := range capacity.WaitSteps {
			if step.Workflow == job.Workflow && step.Job == key {
				planned.WaitStep, _ = capacity.WaitStepOf(step, def)
			}
		}
		run.Jobs = append(run.Jobs, planned)
	}
	return run, nil
}

// lastKey is a job key's own part: a called job's key is its caller's, a slash, and its own.
func lastKey(key string) string {
	return key[strings.LastIndex(key, "/")+1:]
}

// Trigger is an event that starts runs at a moment of the run's clock, apart from every group: a
// copy's own event, an event source's (a schedule, an independent push, a bounded class), or the
// push to the base a group's merge makes. It holds its moment, the recorded moment of the event it
// copies (zero for none), the repository and copy it is of ("" for none), its identity (which keys
// its jobs' draws in place of a group's, and names its declared source where it is a root), the
// pull-request event of the copy's source it plays, where it is one (the model records it as
// pr_event at its moment), the place of the record whose transition made it (nil for an event no
// record of the run makes, such as a source's), and the runs it starts.
type Trigger struct {
	At         time.Time
	RecordedAt time.Time
	Repo       string
	Copy       string
	ID         string
	Event      *sim.PRRecord
	Cause      *int
	Runs       []Run
}

// Pool is one runner pool a capacity run's jobs run in, as its runner policy declares it, and each
// recorded job of a competing repository that holds one of its slots.
type Pool struct {
	capacity.PoolDeclaration
	Occupied []Occupied
}

// Occupied is one recorded job of a competing repository that holds a slot of a pool: the
// repository, its run, attempt and job, its check name, and its recorded start and end. It asks
// for its slot at its recorded start, or at the run's start where it was running already, takes its
// place among the pool's ready jobs by its recorded start, and holds the slot to its recorded end,
// later by as long as a full pool kept it waiting.
type Occupied struct {
	Repository string
	RunID      int64
	RunAttempt int
	JobID      int64
	Name       string
	Outcome    string
	Start, End time.Time
}

// PoolsOf is each pool of policy that is complete, with each recorded job of in's competing
// repositories that holds one of its slots: every job of such a repository that took a runner
// (raw.Job.Ran) with a recorded start and end and whose labels the pool places. A pool whose
// capacity or competing occupancy is not known is no declared pool, and each such pool is named
// among the gaps.
func PoolsOf(policy capacity.RunnerPolicy, in capacity.Inputs) ([]Pool, []capacity.PolicyGap) {
	var pools []Pool
	gaps := []capacity.PolicyGap{}
	var declared []capacity.PoolDeclaration
	for _, p := range policy.Pools {
		if p.Status != capacity.PolicyComplete {
			gaps = append(gaps, capacity.PolicyGap{Reason: "its capacity or its competing occupancy is not known, so it is no declared pool", Subject: "pool " + p.PoolID})
			continue
		}
		declared = append(declared, capacity.PoolDeclaration{Capacity: p.Capacity, Evidence: p.Evidence, Labels: p.Labels, PoolID: p.PoolID, Repositories: p.Repositories})
	}
	for _, p := range declared {
		pool := Pool{PoolDeclaration: p}
		for _, p := range policy.Pools {
			if p.PoolID != pool.PoolID {
				continue
			}
			for _, o := range p.CompetingOccupancy {
				r := in.Repositories[o.Repository]
				if r == nil {
					continue
				}
				for _, id := range slices.Sorted(maps.Keys(r.Jobs)) {
					for _, job := range r.Jobs[id] {
						if !job.Ran() || job.Started == nil || job.Completed == nil || !job.Completed.After(*job.Started) || len(job.Labels) == 0 {
							continue
						}
						if decision := capacity.PoolDecisionFor(declared, o.Repository, job.Labels[0]); decision.PoolID != pool.PoolID {
							continue
						}
						pool.Occupied = append(pool.Occupied, Occupied{Repository: o.Repository, RunID: job.RunID, RunAttempt: job.Attempt,
							JobID: job.ID, Name: job.Name, Outcome: conclusionOf(job), Start: *job.Started, End: *job.Completed})
					}
				}
			}
		}
		pools = append(pools, pool)
	}
	return pools, gaps
}

// JobRef names one job instance for the sources of its work and its outcome: its identity, its
// repository, its run's workflow, event and revision, and its check name.
type JobRef struct {
	Key        sim.JobKey
	Repository string
	Workflow   string
	Event      string
	Revision   string
	Name       string
}

// Work is a job instance's intrinsic work: its intrinsic duration, the runner labels it asks for,
// its steps on that intrinsic time, the recorded source job it came from (nil for a fitted draw),
// and how it was decided.
type Work struct {
	Intrinsic time.Duration
	Labels    []string
	Steps     []capacity.TemplateStep
	Source    *sim.JobSource
	Decision  string
}

// DurationSource gives a job instance its intrinsic work: a recorded template in a capacity run
// (RecordedDurations), a draw from another day's fit in a held-out validation run. An error names
// what it lacked, and the instance then has no attempt.
type DurationSource interface {
	Work(job JobRef, clock sim.JobClock) (Work, error)
}

// Outcome is a job instance's own conclusion and the fit it came from.
type Outcome struct {
	Conclusion string
	Fit        string
}

// OutcomeSource gives a job instance its own outcome: in a capacity run, the rates fitted from the
// recorded merge-group jobs of its name (FittedOutcomes). An error names what it lacked, and the
// instance then has no attempt.
type OutcomeSource interface {
	Outcome(job JobRef, clock sim.JobClock) (Outcome, error)
}

// DecisionRecordedTemplate is how a recorded template decides a job's intrinsic work.
const DecisionRecordedTemplate = "recorded_template"

// RecordedDurations is the recorded templates of a capacity input by what each stands for
// (capacity.JobTemplates): a job instance takes one of the templates of its repository, workflow,
// event, revision and check name, drawn by its identity on a stream of its own
// (sim.DrawJobTemplate).
type RecordedDurations map[capacity.TemplateKey][]capacity.JobTemplate

// Work is the work of the template drawn for job, and an error naming the job where no recorded
// source job of its kind gives one.
func (d RecordedDurations) Work(job JobRef, clock sim.JobClock) (Work, error) {
	templates := d[capacity.TemplateKey{Repository: job.Repository, Workflow: job.Workflow, Event: job.Event, Revision: job.Revision, Name: job.Name}]
	if len(templates) == 0 {
		return Work{}, fmt.Errorf("no recorded source job of %s in %s's %s runs at %s gives a template", job.Name, job.Workflow, job.Event, job.Revision)
	}
	t := templates[clock.DrawOf(sim.DrawJobTemplate, job.Key).IntN(len(templates))]
	return Work{Intrinsic: t.Intrinsic, Labels: t.Labels, Steps: t.Steps, Decision: DecisionRecordedTemplate,
		Source: &sim.JobSource{RunID: t.RunID, RunAttempt: t.RunAttempt, JobID: t.JobID}}, nil
}

// FittedOutcomes is the outcome counts of a capacity input's recorded merge-group jobs by
// repository, workflow and check name (capacity.OutcomeCounts).
type FittedOutcomes map[[3]string]capacity.JobOutcomes

// NewFittedOutcomes keys counts by their repository, workflow and check name.
func NewFittedOutcomes(counts []capacity.JobOutcomes) FittedOutcomes {
	out := FittedOutcomes{}
	for _, c := range counts {
		out[[3]string{c.Repository, c.Workflow, c.Job}] = c
	}
	return out
}

// Outcome is job's own outcome, drawn by its identity (JobClock.Draw) at the rates its recorded
// jobs give: failure at their share of failures, an independent cancel at their share of
// independent cancels, and success otherwise, among the jobs that concluded one of the three. A
// cancel that the cancellation policy joins to a replacement or a removal is the run's own
// transition and no outcome of the job; a rate of none or of all draws nothing. A job none of whose
// recorded jobs concluded one of the three has no fit, which the error names.
func (o FittedOutcomes) Outcome(job JobRef, clock sim.JobClock) (Outcome, error) {
	counts, held := o[[3]string{job.Repository, job.Workflow, job.Name}]
	total := counts.Success + counts.Failure + counts.IndependentCancels
	if !held || total == 0 {
		return Outcome{}, fmt.Errorf("no recorded merge-group job of %s in %s concluded, so its outcome has no fit", job.Name, job.Workflow)
	}
	fit := fmt.Sprintf("%s %s %s: %d success, %d failure, %d independent cancel of the recorded merge-group jobs",
		job.Repository, job.Workflow, job.Name, counts.Success, counts.Failure, counts.IndependentCancels)
	switch total {
	case counts.Success:
		return Outcome{Conclusion: "success", Fit: fit}, nil
	case counts.Failure:
		return Outcome{Conclusion: "failure", Fit: fit}, nil
	case counts.IndependentCancels:
		return Outcome{Conclusion: "cancelled", Fit: fit}, nil
	}
	u := clock.Draw(job.Key).Float64() * float64(total)
	switch {
	case u < float64(counts.Failure):
		return Outcome{Conclusion: "failure", Fit: fit}, nil
	case u < float64(counts.Failure+counts.IndependentCancels):
		return Outcome{Conclusion: "cancelled", Fit: fit}, nil
	}
	return Outcome{Conclusion: "success", Fit: fit}, nil
}

// Config is what a job model takes: the run's mode, the required-check course (nil where it was
// not collected), the declared runner pools, the runs a group's merge_group event starts, the runs
// the push to the base after a group's merge starts (nil for none), the sources of each instance's
// intrinsic work and its outcome, the runs the copies' own events and the event sources start,
// apart from every group, and the cancellation policy of the run's workload (nil where none was
// read: a replaced or removed group's runs then run on to their ends, and the run is incomplete).
type Config struct {
	Mode         sim.CapacityMode
	Course       *capacity.RequiredCheckCourse
	Pools        []Pool
	Runs         func(group sim.JobGroup) ([]Run, error)
	Merged       func(group sim.JobGroup) ([]Run, error)
	Durations    DurationSource
	Outcomes     OutcomeSource
	Triggered    []Trigger
	Cancellation *capacity.CancellationPolicy
	Traces       *capacity.TraceSet
	TraceKeep    map[string]bool
	Background   *BackgroundSchedule
	LimitsDigest string
}

// validate refuses a config the model cannot run: a mode that plays no simulated job, a missing
// source, and a pool of no identity, of no slot, declared twice, or with a competing job that holds
// its slot for no time.
func (c Config) validate() error {
	if c.Mode != sim.ModeSimulatedHistorical && c.Mode != sim.ModeCandidate {
		return fmt.Errorf("the job model runs the simulated modes %s and %s, not %q", sim.ModeSimulatedHistorical, sim.ModeCandidate, c.Mode)
	}
	if c.Runs == nil || c.Durations == nil || c.Outcomes == nil {
		return errors.New("the job model needs the runs of a group's event, and the sources of a job's work and its outcome")
	}
	ids := map[string]bool{}
	for _, p := range c.Pools {
		if p.PoolID == "" || p.Capacity < 1 || ids[p.PoolID] {
			return fmt.Errorf("pool %q has no identity, no slot, or is declared twice", p.PoolID)
		}
		ids[p.PoolID] = true
		for _, o := range p.Occupied {
			if !o.End.After(o.Start) {
				return fmt.Errorf("pool %s: the competing job %d of %s holds its slot for no time", p.PoolID, o.JobID, o.Repository)
			}
		}
	}
	return nil
}

// compareWaiters orders a pool's ready jobs: by the moment each became ready, then by identity.
func compareWaiters(a, b *waiter) int {
	return cmp.Or(a.ready.Compare(b.ready), strings.Compare(a.id, b.id))
}
