package jobs

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// Recorded is recorded-schedule mode's playback of the record's runs and jobs (sim.JobModel), the
// accounting reconstruction of capacity.RecordedSchedule's play: each run's creation, each attempt's
// start and completion, and each job's ready, start and end, at its raw recorded moment with its
// observed outcome, with no queue simulation, no slot wait and no draw. That mode makes no queue
// decision, so no group is ever made of it, and it starts no work of one. A moment before the run's
// start is the state the run enters there, and plays nothing.
type Recorded struct {
	play         capacity.RecordedPlay
	clock        sim.JobClock
	events       []recordedEvent
	next         int
	open         map[string]time.Time
	jobs         map[string][2]time.Time
	traces       *capacity.TraceSet
	keep         map[string]bool
	bg           *BackgroundSchedule
	limitsDigest string
	placements   []recordedPlacement
	openReqs     []*openReq
	from, end    time.Time
	pools        []capacity.RunnerPool
}

type recordedPlacement struct {
	instance  string
	placement *capacity.InstancePlacement
	unreached int
}

// recordedEvent is one record of the play, at its recorded moment, in the order the play makes
// them at one moment.
type recordedEvent struct {
	at    time.Time
	order int
	event sim.CapacityEvent
	open  *openReq
}

// NewRecorded is the playback of play.
func NewRecorded(play capacity.RecordedPlay) *Recorded {
	return &Recorded{play: play, open: map[string]time.Time{}, jobs: map[string][2]time.Time{}}
}

// WithPools supplies the declared pools that recorded runner labels identify. It changes no
// recorded start, runner assignment or end.
func (p *Recorded) WithPools(pools []capacity.RunnerPool) *Recorded {
	p.pools = pools
	return p
}

// WithWindow limits trace binding to jobs that overlap the half-open replay window. It changes no
// recorded instant and does not invent a request start for carry-in activity.
func (p *Recorded) WithWindow(from, end time.Time) *Recorded {
	p.from, p.end = from, end
	return p
}

// WithRequests configures recorded-schedule playback to emit traced request and background API
// events onto sim.Run's clock alongside the recorded runs and jobs.
func (p *Recorded) WithRequests(traces *capacity.TraceSet, keep map[string]bool, bg *BackgroundSchedule, limitsDigest string) *Recorded {
	p.traces, p.keep, p.bg, p.limitsDigest = traces, keep, bg, limitsDigest
	return p
}

// Contributions returns the finalized trace contributions for every recorded job instance played
// with requests, populated with the exact requests emitted through the seam (emitted).
func (p *Recorded) Contributions(emitted map[string][]capacity.PlacedRequest) []capacity.TraceContribution {
	out := make([]capacity.TraceContribution, 0, len(p.placements))
	for _, pl := range p.placements {
		c := pl.placement.Finish(emitted[pl.instance], 0, 0)
		c.Unreached += pl.unreached
		out = append(out, c)
	}
	return out
}

// Begin names each fact the play lacks and puts each record of it on the clock at its recorded
// moment.
func (p *Recorded) Begin(clock sim.JobClock) {
	p.clock = clock
	for _, gap := range p.play.Incomplete {
		clock.Incomplete(gap.Repository + " " + gap.Subject + ": " + gap.Reason)
	}
	now := clock.Now()
	p.from = now
	for _, run := range p.play.Runs {
		p.add(run)
	}
	if p.bg != nil {
		for _, ev := range backgroundEvents(*p.bg, string(sim.ModeRecordedSchedule)) {
			p.events = append(p.events, recordedEvent{at: ev.at, order: len(p.events), event: sim.CapacityEvent{
				Kind: sim.EventBackgroundAPIActivity, RecordedAt: ev.recordedAt, Provenance: ev.provenance,
				Source: ev.source, Background: ev.record,
			}})
		}
	}
	slices.SortStableFunc(p.events, func(a, b recordedEvent) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.order, b.order)) })
	for p.next < len(p.events) && p.events[p.next].at.Before(now) {
		p.next++
	}
	for _, ev := range p.events[p.next:] {
		clock.WakeAt(ev.at)
	}
}

// add puts one recorded run's records on the play: its creation, then for each attempt, the first
// to the latest, its start and completion, and each of its jobs' ready (created_at), start
// (started_at, where a runner ran it) and end (completed_at). The latest attempt's start and
// completion are the run's own; an earlier attempt's are its first job's creation and its last
// job's completion.
func (p *Recorded) add(rec capacity.RecordedRun) {
	run := rec.Run
	id := "recorded:" + strconv.FormatInt(run.ID, 10)
	evidence := selection.Template{Status: selection.Incomplete}
	if rec.Provenance != nil {
		evidence = selection.TemplateOf(*rec.Provenance)
	}
	record := func(attempt int, outcome string) *sim.RunRecord {
		return &sim.RunRecord{Run: id, Attempt: id + "/" + strconv.Itoa(attempt), Number: attempt, Event: run.Event, Workflow: run.Path,
			Revision: evidence.Revision, RevisionStatus: evidence.Status, RevisionProof: evidence.Proof,
			SourceRun: run.ID, SourceAttempt: attempt, Outcome: outcome}
	}
	p.put(run.Created, rec.Repository+"/runs/"+strconv.FormatInt(run.ID, 10), sim.CapacityEvent{Kind: sim.EventWorkflowCreated, Repo: rec.Repository,
		Run: record(run.Attempt, "")})
	attempts := []int{}
	for _, job := range rec.Jobs {
		if !slices.Contains(attempts, job.Attempt) {
			attempts = append(attempts, job.Attempt)
		}
	}
	if !slices.Contains(attempts, run.Attempt) {
		attempts = append(attempts, run.Attempt)
	}
	slices.Sort(attempts)
	for _, attempt := range attempts {
		var started, completed time.Time
		outcome := ""
		for _, job := range rec.Jobs {
			if job.Attempt != attempt {
				continue
			}
			if job.Created != nil && (started.IsZero() || job.Created.Before(started)) {
				started = *job.Created
			}
			if job.Completed != nil && job.Completed.After(completed) {
				completed = *job.Completed
			}
			switch c := conclusionOf(job); {
			case c == "failure" || c == "timed_out":
				outcome = "failure"
			case c == "cancelled" && outcome == "":
				outcome = "cancelled"
			}
		}
		if outcome == "" {
			outcome = "success"
		}
		if attempt == run.Attempt {
			started, outcome = run.Started, run.Conclusion
			completed = time.Time{}
			if run.Status == "completed" {
				completed = run.Updated
			}
		}
		attemptID := id + "/" + strconv.Itoa(attempt)
		source := rec.Repository + "/runs/" + strconv.FormatInt(run.ID, 10) + "/attempts/" + strconv.Itoa(attempt)
		if !started.IsZero() {
			p.put(started, source, sim.CapacityEvent{Kind: sim.EventAttemptStarted, Repo: rec.Repository, Run: record(attempt, "")})
		}
		p.open[attemptID] = completed
		if !completed.IsZero() {
			p.put(completed, source, sim.CapacityEvent{Kind: sim.EventRunCompleted, Repo: rec.Repository, Run: record(attempt, outcome)})
		}
		for _, job := range rec.Jobs {
			if job.Attempt == attempt {
				p.addJob(rec, job, attemptID, evidence.Revision)
			}
		}
	}
}

// addJob puts one recorded job's ready, start and end on the play.
func (p *Recorded) addJob(rec capacity.RecordedRun, job raw.Job, attempt, revision string) {
	instance := "recorded:" + strconv.FormatInt(job.ID, 10)
	source := rec.Repository + "/jobs/" + strconv.FormatInt(job.ID, 10)
	base := sim.JobRecord{Instance: instance, Attempt: attempt, Workflow: rec.Run.Path, Key: job.Name, Name: job.Name,
		DurationSource: "recorded", Source: &sim.JobSource{RunID: job.RunID, RunAttempt: job.Attempt, JobID: job.ID}}
	if len(job.Labels) > 0 {
		base.RunnerLabel = job.Labels[0]
	}
	ran := job.Ran()
	if ran {
		base.Slot = "runner:" + *job.RunnerName
		for _, pool := range p.pools {
			if pool.Status == capacity.PolicyComplete && slices.Contains(pool.Repositories, rec.Repository) && slices.Contains(pool.Labels, base.RunnerLabel) {
				base.Pool = pool.PoolID
				break
			}
		}
	}
	if job.Created != nil {
		base.ReadyAt = *job.Created
		ready := base
		p.put(*job.Created, source, sim.CapacityEvent{Kind: sim.EventJobReady, Repo: rec.Repository, Job: &ready})
	}
	if ran && job.Started != nil {
		base.StartedAt = *job.Started
		started := base
		p.put(*job.Started, source, sim.CapacityEvent{Kind: sim.EventJobStarted, Repo: rec.Repository, Job: &started})
		if p.traces != nil && (p.keep == nil || p.keep[rec.Repository]) &&
			(job.Completed == nil || !job.Completed.Before(p.from)) && (p.end.IsZero() || job.Started.Before(p.end)) {
			var stop *time.Time
			if job.Completed != nil && conclusionOf(job) == "cancelled" {
				stop = new(*job.Completed)
			}
			inst := capacity.TracedInstance{Instance: instance, Repository: rec.Repository, RunID: job.RunID, RunAttempt: job.Attempt,
				JobID: job.ID, Revision: revision, Start: *job.Started, Stop: stop}
			pl, err := p.traces.StartInstance(string(sim.ModeRecordedSchedule), inst)
			if err != nil {
				p.clock.Incomplete(err.Error())
			} else {
				placement := recordedPlacement{instance: instance, placement: pl}
				for _, q := range pl.RecordedRequests(stop) {
					if !p.end.IsZero() && !q.At.Before(p.end) {
						placement.unreached++
						continue
					}
					reqSource := q.TraceID + "/" + strconv.FormatInt(q.RequestSeq, 10)
					if q.At.Before(p.from) {
						// An in-window response is its own recorded input root. Without an
						// emitted start, this request is not invented as open boundary state.
						if q.ResponseAt != nil && !q.ResponseAt.Before(p.from) && (p.end.IsZero() || q.ResponseAt.Before(p.end)) {
							p.put(*q.ResponseAt, reqSource+"/response", sim.CapacityEvent{Kind: sim.EventResponseReceived, Repo: rec.Repository,
								Request: requestRecordOf(instance, q, p.limitsDigest)})
						}
						continue
					}
					recReq := requestRecordOf(instance, q, p.limitsDigest)
					open := &openReq{instance: instance, seq: q.RequestSeq, trace: q.TraceID, startedAt: q.At}
					p.put(q.At, reqSource+"/request", sim.CapacityEvent{Kind: sim.EventRequestStarted, Repo: rec.Repository, Request: recReq})
					p.events[len(p.events)-1].open = open
					if q.ResponseAt != nil {
						if q.ResponseAt.Before(q.At) {
							p.clock.RequestIncomplete(pl.PendingResponse(q))
						} else {
							open.respAt = *q.ResponseAt
							if p.end.IsZero() || q.ResponseAt.Before(p.end) {
								p.put(*q.ResponseAt, reqSource+"/response", sim.CapacityEvent{Kind: sim.EventResponseReceived, Repo: rec.Repository, Request: recReq})
								p.events[len(p.events)-1].open = open
							}
						}
					}
				}
				p.placements = append(p.placements, placement)
			}
		}
	}
	span := [2]time.Time{base.ReadyAt, {}}
	if job.Created == nil && job.Started != nil {
		span[0] = *job.Started
	}
	if job.Completed != nil {
		ended := base
		ended.EndedAt, ended.Outcome, ended.SlotReleased = *job.Completed, conclusionOf(job), ran
		ended.OutcomeFit = "the recorded job's own conclusion"
		span[1] = *job.Completed
		p.put(*job.Completed, source, sim.CapacityEvent{Kind: sim.EventJobEnded, Repo: rec.Repository, Job: &ended})
	}
	p.jobs[instance] = span
}

// conclusionOf is a recorded job's conclusion, "" where GitHub recorded none.
func conclusionOf(job raw.Job) string {
	if job.Conclusion == nil {
		return ""
	}
	return *job.Conclusion
}

// put adds a record of the play at its recorded moment, a recorded root of the recorded run, attempt
// or job source names.
func (p *Recorded) put(at time.Time, source string, ev sim.CapacityEvent) {
	ev.RecordedAt, ev.Provenance, ev.Source = at, sim.ProvenanceRecorded, source
	p.events = append(p.events, recordedEvent{at: at, order: len(p.events), event: ev})
}

// Wake makes each record of the play that falls due at the clock's moment.
func (p *Recorded) Wake(clock sim.JobClock) {
	p.clock = clock
	now := clock.Now()
	for p.next < len(p.events) && !p.events[p.next].at.After(now) {
		ev := p.events[p.next]
		clock.Emit(ev.event)
		if ev.open != nil {
			switch ev.event.Kind {
			case sim.EventRequestStarted:
				p.openReqs = append(p.openReqs, ev.open)
			case sim.EventResponseReceived:
				ev.open.done = true
			}
		}
		p.next++
	}
}

// GroupCreated is never asked of the play, whose mode makes no group, and answers none.
func (p *Recorded) GroupCreated(sim.JobGroup, sim.JobClock) sim.GroupChecks { return sim.GroupChecks{} }

// GroupAtFront changes nothing of the play.
func (p *Recorded) GroupAtFront(string, int, sim.JobClock) {}

// GroupEnded changes nothing of the play.
func (p *Recorded) GroupEnded(string, string, int, sim.JobClock) {}

// Deadline changes nothing of the play, which sets none.
func (p *Recorded) Deadline(string, sim.JobClock) {}

// Open is each recorded attempt and job of the play that has not completed or ended by the run's
// end, with its recorded end where the record gives one (sim.JobBoundary).
func (p *Recorded) Open(end time.Time) sim.OpenWork {
	var work sim.OpenWork
	for _, id := range slices.Sorted(maps.Keys(p.open)) {
		if at := p.open[id]; at.IsZero() || !at.Before(end) {
			work.Attempts = append(work.Attempts, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(p.jobs)) {
		span := p.jobs[id]
		at := span[1]
		if span[0].Before(end) && (at.IsZero() || !at.Before(end)) {
			open := sim.OpenJob{Instance: id, State: "recorded", Until: at}
			if !at.IsZero() {
				open.Remaining = at.Sub(end)
			}
			work.Jobs = append(work.Jobs, open)
		}
	}
	for _, req := range p.openReqs {
		if !req.done {
			work.Requests = append(work.Requests, sim.OpenRequest{Instance: req.instance, RequestSeq: req.seq, TraceID: req.trace,
				StartedAt: req.startedAt, ResponseAt: req.respAt})
		}
	}
	return work
}
