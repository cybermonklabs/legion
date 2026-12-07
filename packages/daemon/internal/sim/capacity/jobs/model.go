// Package jobs is the job model of a capacity run's simulated modes (sim.JobModel), on sim.Run's
// clock: each group's merge_group event, and each copy's own event, starts the runs its selection
// gives; each job instance takes its intrinsic work from a duration source and its own outcome from
// an outcome source, becomes ready when its run starts and its needs have ended, waits for a slot
// of the one declared pool that runs its repository's jobs of its runner label, in ready-time and
// identity order beside the competing repositories' recorded jobs, and holds that slot until its
// effective end. A state-dependent wait (capacity.WaitSteps) is played as events on the clock, not
// as a recorded duration, and a check a job posts is a report of its own, apart from the job's end.
// Each group maps its required-check course to its jobs at its creation and resolves through the
// run's clock once, at the report that first decides it, or fails at its check deadline.
package jobs

import (
	"container/heap"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
)

// actionsApp is GitHub Actions' App id: every job's own check run, and every check a job posts with
// its token, comes from it (a required context's integration_id).
const actionsApp int64 = 15368

// Model is a capacity run's job model. New makes one from its inputs; the run drives it.
type Model struct {
	cfg         Config
	clock       sim.JobClock
	pools       []*pool
	decls       []capacity.PoolDeclaration
	groups      map[string]*group
	runs        []*run
	occupants   []*occupant
	concurrency map[string]*concurrency
	queue       timeline
	seq         uint64
	traced      []*instance
	openReqs    []*openReq
	err         error
}

// New is the job model of cfg, which it refuses where the model cannot run it.
func New(cfg Config) (*Model, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if err := knownRules(); err != nil {
		return nil, err
	}
	m := &Model{cfg: cfg, groups: map[string]*group{}, concurrency: map[string]*concurrency{}}
	for _, p := range cfg.Pools {
		m.pools = append(m.pools, &pool{decl: p.PoolDeclaration, busy: make([]bool, p.Capacity), free: p.Capacity, occupied: p.Occupied})
		m.decls = append(m.decls, p.PoolDeclaration)
	}
	return m, nil
}

// Err is the first runtime refusal, including a trace from another workload revision. The caller
// must discard any partial stream instead of publishing the failed run.
func (m *Model) Err() error { return m.err }

// RequiredCheckDigest is the digest of the required-check course the model reads, the run header's
// required_check_manifest_digest: nil where the course was not collected, which is no known empty
// set.
func (m *Model) RequiredCheckDigest() *string {
	if m.cfg.Course == nil {
		return nil
	}
	digest := m.cfg.Course.Digest
	return &digest
}

// group is one group the queue created: as the run gave it, its required checks as frozen at its
// creation (known where a course version was in force then), the runs its event started, and
// whether it has become the front of its queue, has been resolved and has been ended.
type group struct {
	job      sim.JobGroup
	known    bool
	checks   []*check
	runs     []*run
	front    bool
	resolved bool
	ended    bool
}

// run is one workflow run the model started: its identity and its attempt's, its plan, the group
// whose event started it (nil for any other event), its repository and copy, the identity its
// jobs' keys carry in place of a group's, its job instances, the concurrency group it is in ("" for
// none), whether it waits pending behind a run of that group, whether its cancel was requested, and
// whether it has completed; and the places of its records: its creation, its attempt's start, its
// cancel request, and the latest record of its own (its attempt, a job's or its cancel's), which
// is the transition that completes it.
type run struct {
	id, attempt string
	plan        Run
	group       *group
	repo, copy  string
	keyGroup    string
	instances   []*instance
	concurrency string
	pending     bool
	cancelled   bool
	completed   bool
	created     int
	attempted   int
	cancelAt    int
	last        int
	readyCount  int
}

// The states of a job instance: waiting for its needs, ready and waiting for a slot, running on a
// slot, and ended.
const (
	stateWaiting = iota
	stateReady
	stateRunning
	stateEnded
)

// The roles a job plays beyond its own work: ci.yaml's verdict job, whose outcome is its verdict
// over its needs and which holds a failing verdict until its group is the front; and the large pull
// request's hold, which waits for the approval-time run's verdict.
const (
	roleJob = iota
	roleVerdict
	roleApprovalHold
)

// instance is one job instance: its identity and key, its run and plan, the instances it needs and
// those that need it, why it has no attempt ("" where it has one), whether its selection skipped
// it, its work and outcome, its runner label and pool, its state and moments, its slot, the
// generation of its scheduled end (a later move of the end makes the earlier one stale), its role,
// its hold, the required checks it reports, and, once a cancel stops it, the class of that cancel;
// and the places of its records: its readiness, its start, its end, the record whose transition
// sets its end (its start, the end of its hold, or its cancel), and its cancel request.
type instance struct {
	id          string
	key         sim.JobKey
	run         *run
	job         Job
	needs       []*instance
	dependents  []*instance
	missing     string
	skipped     bool
	work        Work
	outcome     Outcome
	label       string
	pool        *pool
	state       int
	readyAt     time.Time
	startedAt   time.Time
	endAt       time.Time
	slot        int
	gen         uint64
	role        int
	hold        *hold
	checks      []*check
	cancelClass string
	readyPlace  int
	startPlace  int
	endPlace    int
	endCause    int
	cancelPlace int
	trace       *instTrace
}

// failing says whether a conclusion fails a required check: anything but success, a skip or
// neutral.
func failing(conclusion string) bool {
	return conclusion != "success" && conclusion != "skipped" && conclusion != "neutral"
}

// Begin starts the work of the run's start: it names a course that was not collected, and puts on
// the clock each competing job's request for its slot and each copy's own event.
func (m *Model) Begin(clock sim.JobClock) {
	m.clock = clock
	if m.cfg.Course == nil {
		clock.Incomplete(capacity.RequiredChecksNotCollected + ": the run holds no required-check course, which is no known empty set, so no group resolves by its checks")
	}
	now := clock.Now()
	for _, p := range m.pools {
		for i := range p.occupied {
			o := &p.occupied[i]
			if !o.End.After(now) {
				continue
			}
			asks := maxTime(o.Start, now)
			held := &occupant{o: o, pool: p, asks: asks, slot: -1}
			m.occupants = append(m.occupants, held)
			m.push(&action{at: asks, kind: actOccupantReady, occupant: held})
		}
	}
	for i := range m.cfg.Triggered {
		trigger := &m.cfg.Triggered[i]
		m.push(&action{at: maxTime(trigger.At, now), kind: actTrigger, trigger: trigger})
	}
	m.scheduleBackground()
}

// GroupCreated starts the runs of the group's event, each caused by the group's creation record,
// freezes its required checks and its check deadline, and puts the readiness of its runs' first
// jobs on the clock at its creation.
func (m *Model) GroupCreated(job sim.JobGroup, clock sim.JobClock) sim.GroupChecks {
	m.clock = clock
	g := &group{job: job}
	m.groups[job.ID] = g
	frozen := sim.GroupChecks{TimeoutMinutes: job.Settings.CheckResponseTimeoutMinutes}
	if frozen.TimeoutMinutes > 0 {
		frozen.Deadline = job.Created.Add(time.Duration(frozen.TimeoutMinutes) * time.Minute)
	} else {
		clock.Incomplete(fmt.Sprintf("group %s: the queue settings in force at its creation give no check response timeout, so it has no check deadline", job.ID))
	}
	plans, err := m.cfg.Runs(job)
	if err != nil {
		clock.Incomplete(fmt.Sprintf("group %s: the runs of its event: %v", job.ID, err))
	}
	for _, plan := range plans {
		g.runs = append(g.runs, m.startRun(plan, g, job.Repo, job.Copy, job.ID, new(job.Event), nil))
	}
	if m.cfg.Course != nil {
		if version, held := m.cfg.Course.InForce(job.Created); held {
			g.known = true
			frozen.Version, frozen.Digest = version.Version, m.cfg.Course.Digest
			m.mapChecks(g, version)
		} else {
			clock.Incomplete(fmt.Sprintf("group %s: no version of the required-check course was in force at its creation", job.ID))
		}
	}
	frozen.Checks = g.states()
	m.push(&action{at: job.Created, kind: actGroupStart, group: g, cause: job.Event})
	return frozen
}

// GroupAtFront marks the group the front of its queue: each hold of its verdict ends now, caused
// by the queue's change that made it the front (event).
func (m *Model) GroupAtFront(id string, event int, clock sim.JobClock) {
	m.clock = clock
	g := m.groups[id]
	if g == nil || g.ended {
		return
	}
	g.front = true
	m.endFrontHolds(g, holdAtFront, event)
}

// GroupEnded marks the group ended, by the queue's change recorded at event: each hold of its
// verdict ends now, as the group's branch is gone. A group the queue replaced or removed has its
// unfinished runs cancelled by the cancellation policy (cancelGroup); a merged group's push to the
// base starts the runs its push event gives (Config.Merged), at once. The other jobs run on to
// their effective ends. Each is caused by the change.
func (m *Model) GroupEnded(id string, reason string, event int, clock sim.JobClock) {
	m.clock = clock
	g := m.groups[id]
	if g == nil || g.ended {
		return
	}
	g.ended = true
	m.endFrontHolds(g, holdGroupLeft, event)
	switch sim.CapacityEventKind(reason) {
	case sim.EventGroupReplaced, sim.EventGroupRemoved:
		m.cancelGroup(g, sim.CapacityEventKind(reason), event)
	case sim.EventGroupMerged:
		if m.cfg.Merged == nil {
			break
		}
		plans, err := m.cfg.Merged(g.job)
		if err != nil {
			clock.Incomplete(fmt.Sprintf("group %s: the runs of the push to the base after its merge: %v", id, err))
		}
		if len(plans) > 0 {
			now := clock.Now()
			m.push(&action{at: now, kind: actTrigger, cause: event,
				trigger: &Trigger{At: now, Repo: g.job.Repo, Copy: g.job.Copy, ID: id + "|push", Runs: plans, Cause: new(event)}})
		}
	}
}

// Wake runs everything that falls due at the clock's moment, then starts each ready job a pool has
// a free slot for.
func (m *Model) Wake(clock sim.JobClock) {
	m.clock = clock
	now := clock.Now()
	for {
		for len(m.queue) > 0 && !m.queue[0].at.After(now) {
			m.do(heap.Pop(&m.queue).(*action))
		}
		m.dispatch()
		if len(m.queue) == 0 || m.queue[0].at.After(now) {
			return
		}
	}
}

// Deadline fails a group whose required checks have not all concluded at its check deadline,
// counted as a timeout, with each check's observed state: a resolution its creation set, which is
// its cause. A group whose course is unknown takes no such decision.
func (m *Model) Deadline(id string, clock sim.JobClock) {
	m.clock = clock
	g := m.groups[id]
	if g == nil || !g.known || g.resolved || g.ended {
		return
	}
	m.resolve(g, false, true, -1)
}

// startRun starts one run of plan: its creation, caused by the record of the event that started
// it (cause: a group's creation, a pull request's event, the completion of the run it chains from,
// or a group's merge), or, where cause is nil, a root of the declared input source root, the
// trigger's identity, played at its recorded moment where the record gives one; its job instances,
// each prepared, with the instances each needs; and, unless its concurrency group holds it
// pending behind a run in progress (enterConcurrency), its attempt's start. A job no instance
// needs is waiting until its run's start makes it ready.
func (m *Model) startRun(plan Run, g *group, repo, copyID, keyGroup string, cause *int, root *Trigger) *run {
	r := &run{id: keyGroup + "|" + plan.Workflow, plan: plan, group: g, repo: repo, copy: copyID, keyGroup: keyGroup, cancelAt: -1}
	r.attempt = r.id + "|1"
	m.runs = append(m.runs, r)
	created := r.record("")
	ev := sim.CapacityEvent{Kind: sim.EventWorkflowCreated, Repo: repo, Copy: copyID, Cause: cause, Run: &created}
	if cause == nil && root != nil {
		ev.Source, ev.RecordedAt = root.ID, root.RecordedAt
		if !root.RecordedAt.IsZero() {
			ev.Provenance = sim.ProvenanceRecorded
		}
	}
	r.created = m.clock.Emit(ev)
	r.last = r.created
	names := map[string]int{}
	for _, job := range plan.Jobs {
		if job.Calls != "" {
			continue
		}
		names[job.Name]++
		id := r.attempt + "|" + job.Name
		if n := names[job.Name]; n > 1 {
			id += fmt.Sprintf("#%d", n)
		}
		in := &instance{id: id, run: r, job: job, slot: -1,
			key: sim.JobKey{Copy: copyID, Group: keyGroup, Workflow: plan.Workflow, Job: job.Name, Attempt: 1}}
		switch job.Status {
		case selection.JobSelected:
			m.prepare(in)
		case selection.JobSkipped:
			in.skipped = true
		default:
			in.missing = "its selection is incomplete: " + job.Reason
		}
		if in.missing != "" {
			m.clock.Incomplete(fmt.Sprintf("job %s has no attempt: %s", in.id, in.missing))
		}
		r.instances = append(r.instances, in)
	}
	for _, in := range r.instances {
		for _, need := range in.job.Needs {
			matched := false
			for _, other := range r.instances {
				if other.job.Key == need || strings.HasPrefix(other.job.Key, need+"/") {
					in.needs = append(in.needs, other)
					other.dependents = append(other.dependents, in)
					matched = true
				}
			}
			if !matched {
				m.clock.Incomplete(fmt.Sprintf("job %s needs %s, which no job of its run is, so it never becomes ready", in.id, need))
				in.missing = "it needs " + need + ", which no job of its run is"
			}
		}
		if in.role == roleApprovalHold {
			for _, other := range r.instances {
				if other.job.Name == approvalVerdict {
					in.hold.awaited = other
				}
			}
		}
	}
	m.enterConcurrency(r)
	if !r.pending {
		m.attemptStarted(r, r.created)
	}
	return r
}

// record is the run's record, with the outcome given ("" before it completes).
func (r *run) record(outcome string) sim.RunRecord {
	groupID := ""
	if r.group != nil {
		groupID = r.group.job.ID
	}
	return sim.RunRecord{Run: r.id, Attempt: r.attempt, Number: 1, Group: groupID, Event: r.plan.Event, Workflow: r.plan.Workflow,
		Revision: r.plan.Revision, RevisionStatus: r.plan.RevisionStatus, SourceRun: r.plan.SourceRun, SourceAttempt: r.plan.SourceAttempt,
		TemplateRevision: r.plan.TemplateRevision, TemplateStatus: r.plan.TemplateStatus, TemplateProof: r.plan.TemplateProof, Outcome: outcome}
}

// attemptStarted records the start of the run's attempt now, caused by the record at cause: the
// run's creation, or the completion of the run its concurrency group held it pending behind.
func (m *Model) attemptStarted(r *run, cause int) {
	started := r.record("")
	r.attempted = m.clock.Emit(sim.CapacityEvent{Kind: sim.EventAttemptStarted, Repo: r.repo, Copy: r.copy, Cause: new(cause), Run: &started})
	r.last = r.attempted
}

// prepare gives a selected instance its role, its work, its pool and, for a job whose own work
// decides its outcome, that outcome, or the reason it has none, which leaves it with no attempt.
func (m *Model) prepare(in *instance) {
	r := in.run
	in.role, in.hold = roleOf(in.job)
	ref := JobRef{Key: in.key, Repository: r.repo, Workflow: r.plan.Workflow, Event: r.plan.Event, Revision: r.plan.Revision, Name: in.job.Name}
	work, err := m.cfg.Durations.Work(ref, m.clock)
	if err != nil {
		in.missing = "no template: " + err.Error()
		return
	}
	in.work = work
	if len(work.Labels) == 0 {
		in.missing = "its template names no runner label"
		return
	}
	in.label = work.Labels[0]
	pool, reason := m.poolFor(r.repo, work.Labels)
	if pool == nil {
		in.missing = reason
		return
	}
	in.pool = pool
	if in.role != roleJob {
		return
	}
	outcome, err := m.cfg.Outcomes.Outcome(ref, m.clock)
	if err != nil {
		in.missing = "no outcome: " + err.Error()
		return
	}
	in.outcome = outcome
}

// poolFor is the one declared pool that runs repo's jobs of every one of labels, or why none does:
// a label alone moves no job into a pool (capacity.PoolDecisionFor).
func (m *Model) poolFor(repo string, labels []string) (*pool, string) {
	var chosen string
	for _, label := range labels {
		decision := capacity.PoolDecisionFor(m.decls, repo, label)
		if decision.Kind == capacity.PoolIncomplete {
			return nil, decision.Reason
		}
		if chosen != "" && decision.PoolID != chosen {
			return nil, fmt.Sprintf("its runner labels %v name the pools %s and %s", labels, chosen, decision.PoolID)
		}
		chosen = decision.PoolID
	}
	for _, p := range m.pools {
		if p.decl.PoolID == chosen {
			return p, ""
		}
	}
	return nil, fmt.Sprintf("no pool declares runner label %q for %s's jobs", labels[0], repo)
}

// readyIfDue makes a waiting instance ready once every job it needs has ended: a skipped job ends
// there with no runner, a job with an attempt asks its pool for a slot, and one with no attempt
// never becomes ready, so the jobs that need it wait for good. No job of a run that waits pending
// in its concurrency group, or whose cancel was requested, becomes ready. Its readiness is caused
// by the latest of its attempt's start and the end of each job it needs: the transition that
// released it.
func (m *Model) readyIfDue(in *instance) {
	if in.state != stateWaiting || in.missing != "" || in.run.pending || in.run.cancelled {
		return
	}
	cause := in.run.attempted
	for _, need := range in.needs {
		if need.state != stateEnded {
			return
		}
		cause = max(cause, need.endPlace)
	}
	now := m.clock.Now()
	in.readyAt = now
	if in.skipped {
		in.outcome = Outcome{Conclusion: "skipped", Fit: "skipped by its selection"}
		in.endCause = cause
		m.end(in)
		return
	}
	in.state = stateReady
	in.run.readyCount++
	in.readyPlace = m.emitJob(sim.EventJobReady, in, cause)
	in.pool.wait(&waiter{ready: now, id: in.id, instance: in})
}

// start puts a ready instance on a free slot of its pool now, caused by its readiness, and puts
// its next moment on the clock, each caused by its start: its end; for ci.yaml's verdict, its
// verdict and, where a failing verdict holds, the start of its hold; for the large pull request's
// hold, the start of its wait and its job's timeout; and the early post of a failing job that
// posts one.
func (m *Model) start(in *instance, slot int) {
	now := m.clock.Now()
	in.state, in.slot, in.startedAt = stateRunning, slot, now
	in.startPlace = m.emitJob(sim.EventJobStarted, in, in.readyPlace)
	switch in.role {
	case roleVerdict:
		in.outcome = verdictOf(in)
		if failing(in.outcome.Conclusion) && in.hold != nil && in.run.group != nil && in.run.plan.Event == "merge_group" {
			m.startRequests(in, true)
			m.push(&action{at: now.Add(in.stepFrom(in.job.WaitStep)), kind: actHoldBegin, instance: in, cause: in.startPlace})
			return
		}
	case roleApprovalHold:
		m.startRequests(in, true)
		m.push(&action{at: now.Add(in.stepFrom(in.job.WaitStep)), kind: actHoldBegin, instance: in, cause: in.startPlace})
		m.push(&action{at: now.Add(approvalTimeout), kind: actHoldLimit, instance: in, cause: in.startPlace})
		return
	}
	m.startRequests(in, false)
	m.scheduleEnd(in, now.Add(in.work.Intrinsic), in.startPlace)
	if in.job.EarlyPost != nil && failing(in.outcome.Conclusion) && in.run.group != nil {
		m.push(&action{at: now.Add(in.stepTo(in.job.EarlyPost.Step)), kind: actEarlyPost, instance: in, cause: in.startPlace})
	}
}

// scheduleEnd sets the instance's effective end at at, which makes any end it had before stale,
// caused by the record at cause: its start, the end of its hold, or its cancel.
func (m *Model) scheduleEnd(in *instance, at time.Time, cause int) {
	in.gen++
	in.endAt, in.endCause = at, cause
	m.push(&action{at: at, kind: actEnd, instance: in, gen: in.gen, cause: cause})
}

// end ends an instance at the clock's moment, caused by the record its end was set by
// (instance.endCause): its slot is released, its own check reports, each job that needs it becomes
// ready where that was the last need, and its run completes where it was the run's last job.
func (m *Model) end(in *instance) {
	now := m.clock.Now()
	in.state, in.endAt = stateEnded, now
	if in.slot >= 0 {
		in.pool.release(in.slot)
	}
	in.endPlace = m.emitJob(sim.EventJobEnded, in, in.endCause)
	m.reportOwn(in)
	for _, d := range in.dependents {
		m.readyIfDue(d)
	}
	m.completeIfDone(in.run)
}

// completeIfDone completes a run whose every job has ended, with the outcome of its jobs: failure
// where one failed, cancelled where one was cancelled, and success otherwise, caused by the run's
// latest record, the end or the cancel that left no job of it open. A run with a job that has no
// attempt never completes, nor does a run that waits pending. A completed run frees its
// concurrency group for the run pending behind it (leaveConcurrency), and starts each workflow_run
// run its completion starts, once, each caused by the completion.
func (m *Model) completeIfDone(r *run) {
	if r.completed || r.pending || slices.ContainsFunc(r.instances, func(in *instance) bool { return in.state != stateEnded }) {
		return
	}
	r.completed = true
	outcome := "success"
	for _, in := range r.instances {
		switch c := in.outcome.Conclusion; {
		case c == "cancelled" && outcome == "success":
			outcome = "cancelled"
		case failing(c) && c != "cancelled":
			outcome = "failure"
		}
	}
	completed := r.record(outcome)
	place := m.clock.Emit(sim.CapacityEvent{Kind: sim.EventRunCompleted, Repo: r.repo, Copy: r.copy, Cause: new(r.last), Run: &completed})
	r.last = place
	m.leaveConcurrency(r, place)
	for _, plan := range r.plan.Chained {
		child := m.startRun(plan, nil, r.repo, r.copy, r.id, new(place), nil)
		for _, in := range child.instances {
			m.readyIfDue(in)
		}
		m.completeIfDone(child)
	}
}

// emitJob records the instance's job_ready, job_started or job_ended, caused by the record at
// cause, as the latest record of the instance's run, and answers its place.
func (m *Model) emitJob(kind sim.CapacityEventKind, in *instance, cause int) int {
	record := &sim.JobRecord{
		Instance: in.id, Attempt: in.run.attempt, Workflow: in.run.plan.Workflow, Key: in.job.Key, Name: in.job.Name,
		RunnerLabel: in.label, ReadyAt: in.readyAt, Intrinsic: in.work.Intrinsic, DurationSource: in.work.Decision, Source: in.work.Source,
	}
	if in.run.group != nil {
		record.Group = in.run.group.job.ID
	}
	for _, v := range in.job.Matrix {
		record.Matrix = append(record.Matrix, sim.MatrixValue{Key: v.Key, Value: fmt.Sprint(v.Value)})
	}
	for _, need := range in.needs {
		record.Needs = append(record.Needs, need.id)
	}
	if in.pool != nil {
		record.Pool = in.pool.decl.PoolID
	}
	if in.slot >= 0 {
		record.Slot, record.StartedAt = in.pool.slotID(in.slot), in.startedAt
	}
	if kind == sim.EventJobEnded {
		record.EndedAt, record.Outcome, record.OutcomeFit, record.SlotReleased = in.endAt, in.outcome.Conclusion, in.outcome.Fit, in.slot >= 0
		if failing(in.outcome.Conclusion) {
			record.FailureCauses = []string{in.outcome.Fit}
		}
		switch {
		case in.cancelClass != "":
			record.CancelClass = in.cancelClass
		case in.outcome.Conclusion == "cancelled":
			record.CancelClass = cancelIndependent
		}
	}
	place := m.clock.Emit(sim.CapacityEvent{Kind: kind, Repo: in.run.repo, Copy: in.run.copy, Cause: new(cause), Job: record})
	in.run.last = max(in.run.last, place)
	return place
}

// stepFrom is where the step named begins on the instance's intrinsic time, its whole intrinsic
// time where its template holds no step of that name.
func (in *instance) stepFrom(name string) time.Duration {
	for _, step := range in.work.Steps {
		if step.Name == name {
			return step.From
		}
	}
	return in.work.Intrinsic
}

// stepTo is where the step named ends on the instance's intrinsic time, its whole intrinsic time
// where its template holds no step of that name.
func (in *instance) stepTo(name string) time.Duration {
	for _, step := range in.work.Steps {
		if step.Name == name {
			return step.To
		}
	}
	return in.work.Intrinsic
}

// maxTime is the later of two moments.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// The kinds of the model's own moments. actDispatch does nothing but wake the model, so a slot a
// change the run made outside a wake freed, or a job it made ready, is taken at once.
const (
	actGroupStart = iota
	actTrigger
	actEnd
	actEarlyPost
	actHoldBegin
	actPoll
	actHoldLimit
	actOccupantReady
	actOccupantEnd
	actDispatch
	actRequest
	actResponse
	actBackground
)

// action is one moment the model put on the clock: when, the order it was put there in (the last
// tie of one instant), its kind, and what it is of, with the generation of an instance's end it
// stands for and the place of the record whose transition put it there, which causes what it does.
type action struct {
	at       time.Time
	seq      uint64
	kind     int
	group    *group
	trigger  *Trigger
	instance *instance
	occupant *occupant
	req      *scheduledReq
	bg       *scheduledBg
	gen      uint64
	cause    int
}

// timeline is the model's moments, earliest first, as a heap.
type timeline []*action

func (t timeline) Len() int { return len(t) }
func (t timeline) Less(i, j int) bool {
	if !t[i].at.Equal(t[j].at) {
		return t[i].at.Before(t[j].at)
	}
	return t[i].seq < t[j].seq
}
func (t timeline) Swap(i, j int) { t[i], t[j] = t[j], t[i] }
func (t *timeline) Push(x any)   { *t = append(*t, x.(*action)) }
func (t *timeline) Pop() any {
	old := *t
	last := old[len(old)-1]
	*t = old[:len(old)-1]
	return last
}

// push puts a moment on the model's timeline and asks the run to wake the model then.
func (m *Model) push(a *action) {
	m.seq++
	a.seq = m.seq
	heap.Push(&m.queue, a)
	m.clock.WakeAt(a.at)
}

// do runs one moment of the model's. A trigger's pull request event is a recorded root of the
// trigger's identity, and the runs the trigger starts are caused by it, or by the record the
// trigger names (Trigger.Cause), or, for neither, are roots of the trigger's own declared source.
func (m *Model) do(a *action) {
	switch a.kind {
	case actGroupStart:
		m.groupStart(a.group)
	case actTrigger:
		cause, root := a.trigger.Cause, a.trigger
		if pr := a.trigger.Event; pr != nil {
			record := *pr
			cause = new(m.clock.Emit(sim.CapacityEvent{Kind: sim.EventPREvent, RecordedAt: a.trigger.RecordedAt, Provenance: sim.ProvenanceRecorded,
				Repo: a.trigger.Repo, Copy: a.trigger.Copy, Source: a.trigger.ID, PR: &record}))
		}
		for _, plan := range a.trigger.Runs {
			r := m.startRun(plan, nil, a.trigger.Repo, a.trigger.Copy, a.trigger.ID, cause, root)
			for _, in := range r.instances {
				m.readyIfDue(in)
			}
			m.completeIfDone(r)
		}
	case actEnd:
		if in := a.instance; in.state == stateRunning && in.gen == a.gen {
			m.end(in)
		}
	case actEarlyPost:
		m.earlyPost(a.instance, a.cause)
	case actHoldBegin:
		m.holdBegin(a.instance, a.cause)
	case actPoll:
		m.poll(a.instance, a.cause)
	case actHoldLimit:
		m.holdLimit(a.instance, a.cause)
	case actOccupantReady:
		o := a.occupant
		o.pool.wait(&waiter{ready: o.o.Start, id: o.id(), occupant: o})
		o.readyPlace = m.emitOccupant(sim.EventJobReady, o, time.Time{}, nil)
	case actOccupantEnd:
		m.occupantEnd(a.occupant)
	case actRequest:
		m.doRequest(a)
	case actResponse:
		m.doResponse(a)
	case actBackground:
		m.doBackground(a)
	}
}

// groupStart makes the first jobs of a group's runs ready at its creation, completes a run with no
// job, and resolves a group whose required checks are all concluded already: a known empty set at
// once, a resolution its creation causes.
func (m *Model) groupStart(g *group) {
	for _, r := range g.runs {
		for _, in := range r.instances {
			m.readyIfDue(in)
		}
		m.completeIfDone(r)
	}
	m.evaluate(g, -1)
}
