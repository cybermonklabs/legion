package compare

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// Stream is one capacity run's stream as the comparison reads it: its mode, its span [From, End),
// each workflow run it created, each job instance it ran, each traced request and response it
// played at its instant (`simulation_from` plus the event's `sim_at_ns`), each background caller's
// activity it played, and each budget's combined use as the run's own accounting gives it.
type Stream struct {
	Mode       string
	From, End  time.Time
	Runs       []StreamRun
	Jobs       []StreamJob
	Requests   []StreamRequest
	Background []StreamActivity
	Budgets    []StreamBudget
}

// StreamRun is one workflow run the stream created (workflow_created): its repository, workflow
// path and event, its moment, and the recorded run it plays or follows as its template (0 for none).
type StreamRun struct {
	Repository string
	Workflow   string
	Event      string
	At         time.Time
	SourceRun  int64
}

// StreamJob is one job instance the stream ran: its repository and identity, its recorded source
// job (nil where it names none), and the moments it became ready (job_ready), took a runner
// (job_started) and reached its effective end (job_ended), each nil where the stream gives none.
type StreamJob struct {
	Repository string
	Instance   string
	Source     *sim.JobSource
	Ready      *time.Time
	Started    *time.Time
	Ended      *time.Time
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
// where no reset was observed, ResetPhaseKnown false), and each bounded contribution it holds.
type StreamBudget struct {
	Budget           capacity.BudgetKey
	RollingPeak      capacity.Peak
	ResetWindowPeaks []capacity.Peak
	ResetPhaseKnown  bool
	Bounded          []capacity.BoundedContribution
}

// StreamOf is the stream of one capacity run over [from, end) as the comparison reads it: report's
// workflow runs and job instances, each request and response of contributions (the run's trace
// placement, capacity.TraceSet.Place) at its placed instant, each background caller's events the
// accounting played (capacity.Accounting.Played), and each budget's combined use the accounting
// gives.
func StreamOf(report *sim.CapacityReport, from, end time.Time, contributions []capacity.TraceContribution, accounting capacity.Accounting) Stream {
	s := Stream{Mode: string(report.Mode), From: from, End: end}
	jobs := map[[2]string]int{}
	for _, ev := range report.Events {
		switch {
		case ev.Kind == sim.EventWorkflowCreated && ev.Run != nil:
			s.Runs = append(s.Runs, StreamRun{Repository: ev.Repo, Workflow: ev.Run.Workflow, Event: ev.Run.Event, At: ev.At, SourceRun: ev.Run.SourceRun})
		case ev.Job != nil && (ev.Kind == sim.EventJobReady || ev.Kind == sim.EventJobStarted || ev.Kind == sim.EventJobEnded):
			key := [2]string{ev.Repo, ev.Job.Instance}
			i, held := jobs[key]
			if !held {
				i = len(s.Jobs)
				jobs[key] = i
				s.Jobs = append(s.Jobs, StreamJob{Repository: ev.Repo, Instance: ev.Job.Instance})
			}
			job := &s.Jobs[i]
			if job.Source == nil {
				job.Source = ev.Job.Source
			}
			at := ev.At
			switch ev.Kind {
			case sim.EventJobReady:
				job.Ready = &at
			case sim.EventJobStarted:
				job.Started = &at
			default:
				job.Ended = &at
			}
		}
	}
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
			ResetPhaseKnown: b.ResetPhaseKnown, Bounded: b.Bounded})
	}
	return s
}
