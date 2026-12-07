package jobs

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// Played is what trace placement and the API accounting read of a capacity run's records, taken
// in as the run makes them (sim.EventSink), so no reader holds the run's records whole: each job
// instance that took a runner, as TracedInstances reads it; each run cancel, as Cancels reads it;
// and the population of copies, as PopulationOf reads it. Keep names the repositories whose
// instances it reads, nil for every one.
type Played struct {
	keep       map[string]bool
	revisions  map[string]string
	started    map[string]int
	attempts   map[string]string
	ready      map[string]int
	traced     []capacity.TracedInstance
	cancels    []capacity.SimulatedCancel
	copies     map[string]int
	population capacity.Population
	emitted    map[string][]capacity.PlacedRequest
	reqIndex   map[reqKey]int
}

type reqKey struct {
	instance string
	traceID  string
	seq      int64
}

// NewPlayed is a reader of the records of a run that reads the instances of keep's repositories
// (every repository's where keep is nil).
func NewPlayed(keep map[string]bool) *Played {
	return &Played{keep: keep, revisions: map[string]string{}, started: map[string]int{}, attempts: map[string]string{}, ready: map[string]int{},
		copies: map[string]int{}, emitted: map[string][]capacity.PlacedRequest{}, reqIndex: map[reqKey]int{}}
}

// Begin reads nothing of the run's start.
func (p *Played) Begin(sim.CapacityStart) {}

// Event takes in one record of the run.
func (p *Played) Event(ev sim.CapacityEvent) {
	switch {
	case ev.Kind == sim.EventRequestStarted && ev.Request != nil:
		q := ev.Request
		key := reqKey{q.Instance, q.TraceID, q.RequestSeq}
		p.reqIndex[key] = len(p.emitted[q.Instance])
		p.emitted[q.Instance] = append(p.emitted[q.Instance], capacity.PlacedRequest{
			TraceID: q.TraceID, RequestSeq: q.RequestSeq, At: ev.At, Request: traceRequestFrom(q), Part: q.Part,
		})
	case ev.Kind == sim.EventResponseReceived && ev.Request != nil:
		q := ev.Request
		if idx, held := p.reqIndex[reqKey{q.Instance, q.TraceID, q.RequestSeq}]; held {
			p.emitted[q.Instance][idx].ResponseAt = new(ev.At)
		}
	case ev.Kind == sim.EventReadyArrival && ev.Arrival != nil:
		p.copies[ev.Copy] = len(p.population.Copies)
		p.population.Copies = append(p.population.Copies, capacity.PopulationCopy{Source: ev.Arrival.SourcePR, ReadyAt: ev.Arrival.ReadyAt})
	case ev.Kind == sim.EventCopyOutcome:
		if i, held := p.copies[ev.Copy]; held {
			p.population.Copies[i].End = ev.At
		}
	case ev.Cancel != nil && ev.Kind == sim.EventRunCancelRequested:
		p.cancels = append(p.cancels, capacity.SimulatedCancel{Repository: ev.Repo, Attempt: ev.Cancel.Attempt, Act: ev.Cancel.Rule, Reason: ev.Cancel.Reason,
			At: ev.Cancel.RequestAt, Stop: ev.Cancel.RequestAt})
	case ev.Cancel != nil && ev.Kind == sim.EventJobCancelRequested:
		i := slices.IndexFunc(p.cancels, func(c capacity.SimulatedCancel) bool {
			return c.Repository == ev.Repo && c.Attempt == ev.Cancel.Attempt && c.At.Equal(ev.Cancel.RequestAt)
		})
		if i >= 0 && ev.Cancel.StopAt.After(p.cancels[i].Stop) {
			p.cancels[i].Stop = ev.Cancel.StopAt
		}
	case ev.Run != nil && (ev.Kind == sim.EventWorkflowCreated || ev.Kind == sim.EventAttemptStarted):
		p.revisions[ev.Run.Attempt] = ev.Run.Revision
	case ev.Kind == sim.EventJobReady && ev.Job != nil && ev.Job.Attempt != "":
		p.ready[ev.Job.Attempt]++
	case ev.Kind == sim.EventJobWaitChanged && ev.Wait != nil:
		if i, held := p.started[ev.Wait.Instance]; held {
			p.traced[i].Waits = waitChanged(p.traced[i].Waits, ev, p.ready[p.attempts[ev.Wait.Instance]])
		}
	case ev.Kind == sim.EventCheckReported && ev.Check != nil && ev.Check.Policy == policyEarlyPost:
		if i, held := p.started[ev.Check.Instance]; held {
			p.traced[i].Posts = append(p.traced[i].Posts, ev.At)
		}
	case ev.Job == nil || ev.Job.Attempt == "" || ev.Job.Source == nil || p.keep != nil && !p.keep[ev.Repo]:
	case ev.Kind == sim.EventJobStarted:
		p.started[ev.Job.Instance], p.attempts[ev.Job.Instance] = len(p.traced), ev.Job.Attempt
		p.traced = append(p.traced, capacity.TracedInstance{Instance: ev.Job.Instance, Repository: ev.Repo, RunID: ev.Job.Source.RunID,
			RunAttempt: ev.Job.Source.RunAttempt, JobID: ev.Job.Source.JobID, Revision: p.revisions[ev.Job.Attempt], Start: ev.Job.StartedAt})
	case ev.Kind == sim.EventJobEnded:
		i, held := p.started[ev.Job.Instance]
		if !held || ev.Job.CancelClass == "" && ev.Job.Outcome != "cancelled" {
			return
		}
		stop := ev.Job.EndedAt
		p.traced[i].Stop = &stop
	}
}

// Traced is each job instance of the run that took a runner, as trace placement reads it
// (capacity.TraceSet.Place), in the order the run started them: its repository, the recorded source
// job it stands for (the recorded job itself in recorded-schedule mode, the source of its intrinsic
// work in a simulated mode), the revision its run ran at, its start on the run's clock, where a
// cancel stopped it its effective stop, each wait its hold made (its job_wait_changed records: its
// start, its end, and each read with the count of jobs its run attempt had made ready by then), and
// each early post its check-post step made. A competing repository's recorded job, which plays no
// attempt of the run's own, and a job of a repository the reader does not keep are left out.
func (p *Played) Traced() []capacity.TracedInstance { return p.traced }

// EmittedRequests is the placed requests read directly from request_started and response_received
// events on the emission seam, keyed by job instance ID.
func (p *Played) EmittedRequests() map[string][]capacity.PlacedRequest { return p.emitted }

// Cancels is each run cancel the run requested (run_cancel_requested), in the order the run made
// them: the repository, the attempt, the act of the cancellation policy that made it, why, when,
// and its effective stop, the latest stop its job_cancel_requested records give a job of the
// attempt (the request itself where they stop none).
func (p *Played) Cancels() []capacity.SimulatedCancel { return p.cancels }

// Population is the population of copies the run played, which an open_copy_per_hour caller's
// target-load count reads (capacity.Population): each copy that arrived (ready_arrival), by its
// source pull request, from its recorded ready second (a carry-in copy's is before the span, and the
// accounting opens it at the span's start) to its one terminal copy_outcome; and m, the highest
// number of copies arrivals, the ready-arrival manifest's copies, give one source.
func (p *Played) Population(arrivals []sim.CapacityArrival) capacity.Population {
	out := p.population
	out.Copies = slices.Clone(out.Copies)
	sources := map[string]int64{}
	for _, a := range arrivals {
		key := fmt.Sprintf("%s#%d", a.Repo, a.PullRequest)
		sources[key]++
		out.Multiplicity = max(out.Multiplicity, sources[key])
	}
	return out
}

// TracedInstances is Played.Traced of the records events, of keep's repositories.
func TracedInstances(events []sim.CapacityEvent, keep map[string]bool) []capacity.TracedInstance {
	return playedOf(events, keep).Traced()
}

// Cancels is Played.Cancels of the records events.
func Cancels(events []sim.CapacityEvent) []capacity.SimulatedCancel {
	return playedOf(events, nil).Cancels()
}

// PopulationOf is Played.Population of the records events.
func PopulationOf(events []sim.CapacityEvent, arrivals []sim.CapacityArrival) capacity.Population {
	return playedOf(events, nil).Population(arrivals)
}

// playedOf is the reader of keep's repositories once it has taken in events.
func playedOf(events []sim.CapacityEvent, keep map[string]bool) *Played {
	p := NewPlayed(keep)
	for _, ev := range events {
		p.Event(ev)
	}
	return p
}

// waitChanged is waits with one job_wait_changed record of the instance taken in: the record that
// first names a wait step begins its wait, a read is a read of it with the jobs listed then, and a
// record that waits no more ends it.
func waitChanged(waits []capacity.ModeledWait, ev sim.CapacityEvent, listed int) []capacity.ModeledWait {
	i := slices.IndexFunc(waits, func(w capacity.ModeledWait) bool { return w.Reason == ev.Wait.Reason })
	if i < 0 {
		waits, i = append(waits, capacity.ModeledWait{Reason: ev.Wait.Reason, Start: ev.At}), len(waits)
	}
	w := &waits[i]
	if ev.Wait.Read > 0 {
		w.Reads = append(w.Reads, capacity.WaitRead{At: ev.At, Listed: listed})
	}
	if !ev.Wait.Waiting {
		w.End = new(ev.At)
	}
	return waits
}
