package compare

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// Stream is one capacity run's stream as the comparison reads it: its mode, its span [From, End),
// each copy that arrived, each group the queue created, each workflow run it created, each job
// instance it ran, each traced request and response it played at its instant (`simulation_from`
// plus the event's `sim_at_ns`), each background caller's activity it played, each budget's
// combined use as the run's own accounting gives it, the mode-report entry of each caller whose
// target-load contribution rests on a model, and each competitor's contribution its boundary
// snapshot names over a part of the span the competitor's record leaves uncovered.
type Stream struct {
	Mode          string
	From, End     time.Time
	Arrivals      []StreamArrival
	Groups        []StreamGroup
	Runs          []StreamRun
	Jobs          []StreamJob
	Requests      []StreamRequest
	Background    []StreamActivity
	Budgets       []StreamBudget
	Modeled       []capacity.ModeEntry
	Contributions []sim.Contribution
}

// StreamArrival is one copy's ready arrival (ready_arrival): the copy, and the repository and number
// of the pull request it copies.
type StreamArrival struct {
	Copy        string
	Repository  string
	PullRequest int
}

// StreamGroup is one group the queue created (group_created): its identity, its repository and the
// copy it was built for, its moment, and the required checks the job model froze for it, with the
// course's version and digest ("" where none was in force, or none was collected).
type StreamGroup struct {
	Group         string
	Repository    string
	Copy          string
	At            time.Time
	ChecksVersion string
	ChecksDigest  string
	Checks        []sim.RequiredCheckState
}

// StreamRun is one workflow run the stream created (workflow_created): its repository, its identity
// and its attempt's with the attempt's number, the copy and the group whose event started it ("" for
// none), its workflow path and event, its moment, and the recorded run it plays or follows as its
// template (0 for none).
type StreamRun struct {
	Repository string
	Run        string
	Attempt    string
	Number     int
	Copy       string
	Group      string
	Workflow   string
	Event      string
	At         time.Time
	SourceRun  int64
}

// StreamJob is one job instance the stream ran: its repository and identity, the copy and the
// workflow attempt it is of ("" for a competing repository's recorded job, which plays no attempt of
// the run's own, Recorded), its workflow, job key, check name and matrix leg, the runner pool it ran
// in ("" where it names none), its recorded source job (nil where it names none), the moments it
// became ready (job_ready), took a runner (job_started) and reached its effective end (job_ended),
// each nil where the stream gives none, the outcome and cancel class its end gives, and each change
// of its state-dependent wait (job_wait_changed).
type StreamJob struct {
	Repository  string
	Instance    string
	Copy        string
	Attempt     string
	Recorded    bool
	Workflow    string
	Key         string
	Name        string
	Matrix      []sim.MatrixValue
	Pool        string
	Source      *sim.JobSource
	Ready       *time.Time
	Started     *time.Time
	Ended       *time.Time
	Outcome     string
	CancelClass string
	Waits       []StreamWait
}

// StreamWait is one change of a job instance's state-dependent wait (job_wait_changed): the step
// that waits, the state that controls the wait then, whether the wait goes on after it, and its
// moment.
type StreamWait struct {
	Reason  string
	State   string
	Waiting bool
	At      time.Time
}

// StreamRequest is one traced request or response the stream played (request_started,
// response_received): the job instance, the trace, the request's sequence and the event, its
// instant, and the request as its trace holds it, with its budget and charge.
type StreamRequest struct {
	Instance   string
	TraceID    string
	RequestSeq int64
	Event      string
	At         time.Time
	Request    capacity.TraceRequest
}

// Key is the event the stream request is of.
func (r StreamRequest) Key() EventKey {
	return EventKey{TraceID: r.TraceID, RequestSeq: r.RequestSeq, Event: r.Event}
}

// StreamActivity is one event a background caller made in the stream (background_api_activity):
// the caller, its budget, and the event with its instant, requests and charge.
type StreamActivity struct {
	CallerID string
	Budget   capacity.BudgetKey
	Event    capacity.ObservedEvent
}

// StreamBudget is one budget's combined use as the run's own accounting gives it: its busiest
// rolling 60 minutes, its reset-window peaks in the order of their resets (the busiest rolling hour
// where no reset was observed, ResetPhaseKnown false), each bounded contribution it holds, and the
// callers whose target-load count rests on a model, with the busiest hour and the reset windows
// again without them (nil where it has none).
type StreamBudget struct {
	Budget                         capacity.BudgetKey
	RollingPeak                    capacity.Peak
	ResetWindowPeaks               []capacity.Peak
	ResetPhaseKnown                bool
	Bounded                        []capacity.BoundedContribution
	ModeledCallers                 []string
	RollingPeakWithoutModeled      *capacity.Peak
	ResetWindowPeaksWithoutModeled []capacity.Peak
}

// StreamReader is the comparison's reader of one capacity run's records over [from, end), taken in
// as the run makes them (sim.EventSink), so the comparison reads exactly the records the run's
// event stream holds and holds no stream whole: the run's copies, groups, workflow runs, job
// instances with their pools and waits, and boundary contributions.
type StreamReader struct {
	s    Stream
	jobs map[[2]string]int
}

// NewStreamReader is a reader of a run of mode over [from, end).
func NewStreamReader(mode string, from, end time.Time) *StreamReader {
	return &StreamReader{s: Stream{Mode: mode, From: from, End: end}, jobs: map[[2]string]int{}}
}

// Begin reads nothing of the run's start.
func (r *StreamReader) Begin(sim.CapacityStart) {}

// job is the stream's job instance of repo, made the first time a record names it.
func (r *StreamReader) job(repo, instance string) *StreamJob {
	key := [2]string{repo, instance}
	i, held := r.jobs[key]
	if !held {
		i = len(r.s.Jobs)
		r.jobs[key] = i
		r.s.Jobs = append(r.s.Jobs, StreamJob{Repository: repo, Instance: instance})
	}
	return &r.s.Jobs[i]
}

// Event takes in one record of the run.
func (r *StreamReader) Event(ev sim.CapacityEvent) {
	s := &r.s
	switch {
	case ev.Kind == sim.EventReadyArrival && ev.Arrival != nil:
		_, number, _ := strings.Cut(ev.Arrival.SourcePR, "#")
		pull, _ := strconv.Atoi(number)
		s.Arrivals = append(s.Arrivals, StreamArrival{Copy: ev.Copy, Repository: ev.Repo, PullRequest: pull})
	case ev.Kind == sim.EventGroupCreated && ev.Group != nil:
		s.Groups = append(s.Groups, StreamGroup{Group: ev.Group.Group, Repository: ev.Repo, Copy: ev.Copy, At: ev.At, ChecksVersion: ev.Group.ChecksVersion,
			ChecksDigest: ev.Group.ChecksDigest, Checks: ev.Group.Checks})
	case ev.Kind == sim.EventWorkflowCreated && ev.Run != nil:
		s.Runs = append(s.Runs, StreamRun{Repository: ev.Repo, Run: ev.Run.Run, Attempt: ev.Run.Attempt, Number: ev.Run.Number, Copy: ev.Copy,
			Group: ev.Run.Group, Workflow: ev.Run.Workflow, Event: ev.Run.Event, At: ev.At, SourceRun: ev.Run.SourceRun})
	case ev.Kind == sim.EventJobWaitChanged && ev.Wait != nil:
		j := r.job(ev.Repo, ev.Wait.Instance)
		j.Waits = append(j.Waits, StreamWait{Reason: ev.Wait.Reason, State: ev.Wait.State, Waiting: ev.Wait.Waiting, At: ev.At})
	case ev.Kind == sim.EventBoundarySnapshot && ev.Boundary != nil:
		s.Contributions = append(s.Contributions, ev.Boundary.Contributions...)
	case ev.Job != nil && (ev.Kind == sim.EventJobReady || ev.Kind == sim.EventJobStarted || ev.Kind == sim.EventJobEnded):
		j := r.job(ev.Repo, ev.Job.Instance)
		if j.Source == nil {
			j.Source = ev.Job.Source
		}
		j.Copy, j.Attempt, j.Recorded = cmp.Or(j.Copy, ev.Copy), cmp.Or(j.Attempt, ev.Job.Attempt), j.Recorded || ev.Provenance == sim.ProvenanceRecorded
		j.Workflow, j.Key, j.Name, j.Pool = cmp.Or(j.Workflow, ev.Job.Workflow), cmp.Or(j.Key, ev.Job.Key), cmp.Or(j.Name, ev.Job.Name), cmp.Or(j.Pool, ev.Job.Pool)
		if j.Matrix == nil {
			j.Matrix = ev.Job.Matrix
		}
		at := ev.At
		switch ev.Kind {
		case sim.EventJobReady:
			j.Ready = &at
		case sim.EventJobStarted:
			j.Started = &at
		default:
			j.Ended, j.Outcome, j.CancelClass = &at, ev.Job.Outcome, ev.Job.CancelClass
		}
	}
}

// Stream is the run's stream as the comparison reads it once the run has ended: its records as
// the reader took them in, each request and response of contributions (the run's trace placement,
// capacity.TraceSet.Place) at its placed instant, each background caller's events the accounting
// played (capacity.Accounting.Played), each budget's combined use the accounting gives, with and
// without its modeled callers, and the accounting's mode-report entries.
func (r *StreamReader) Stream(contributions []capacity.TraceContribution, accounting capacity.Accounting) Stream {
	s := r.s
	for _, c := range contributions {
		for _, p := range c.Requests {
			s.Requests = append(s.Requests, StreamRequest{Instance: c.Instance, TraceID: p.TraceID, RequestSeq: p.RequestSeq, Event: EventRequest, At: p.At, Request: p.Request})
			if p.ResponseAt != nil {
				s.Requests = append(s.Requests, StreamRequest{Instance: c.Instance, TraceID: p.TraceID, RequestSeq: p.RequestSeq, Event: EventResponse, At: *p.ResponseAt,
					Request: p.Request})
			}
		}
	}
	for _, c := range accounting.Played {
		for _, ev := range c.Events {
			s.Background = append(s.Background, StreamActivity{CallerID: c.CallerID, Budget: c.Budget, Event: ev})
		}
	}
	for _, b := range accounting.Budgets {
		s.Budgets = append(s.Budgets, StreamBudget{Budget: b.Budget, RollingPeak: b.RollingPeak, ResetWindowPeaks: b.ResetWindowPeaks,
			ResetPhaseKnown: b.ResetPhaseKnown, Bounded: b.Bounded, ModeledCallers: b.ModeledCallers, RollingPeakWithoutModeled: b.RollingPeakWithoutModeled,
			ResetWindowPeaksWithoutModeled: b.ResetWindowPeaksWithoutModeled})
	}
	s.Modeled = accounting.Modeled
	return s
}

// StreamOf is the stream of a run of mode over [from, end) whose records are events, as a
// StreamReader reads them, with its placed requests and its accounting (StreamReader.Stream).
func StreamOf(mode string, events []sim.CapacityEvent, from, end time.Time, contributions []capacity.TraceContribution, accounting capacity.Accounting) Stream {
	r := NewStreamReader(mode, from, end)
	for _, ev := range events {
		r.Event(ev)
	}
	return r.Stream(contributions, accounting)
}
