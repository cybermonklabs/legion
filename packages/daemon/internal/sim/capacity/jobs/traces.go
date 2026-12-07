package jobs

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// PopulationOf is the population of copies report played, which an open_copy_per_hour caller's
// target-load count reads (capacity.Population): each copy that arrived (ready_arrival), by its
// source pull request, from its recorded ready second (a carry-in copy's is before the span, and the
// accounting opens it at the span's start) to its one terminal copy_outcome; and m, the highest
// number of copies arrivals, the ready-arrival manifest's copies, give one source.
func PopulationOf(report *sim.CapacityReport, arrivals []sim.CapacityArrival) capacity.Population {
	var out capacity.Population
	copies := map[string]int{}
	for _, ev := range report.Events {
		switch {
		case ev.Kind == sim.EventReadyArrival && ev.Arrival != nil:
			copies[ev.Copy] = len(out.Copies)
			out.Copies = append(out.Copies, capacity.PopulationCopy{Source: ev.Arrival.SourcePR, ReadyAt: ev.Arrival.ReadyAt})
		case ev.Kind == sim.EventCopyOutcome:
			if i, held := copies[ev.Copy]; held {
				out.Copies[i].End = ev.At
			}
		}
	}
	sources := map[string]int64{}
	for _, a := range arrivals {
		key := fmt.Sprintf("%s#%d", a.Repo, a.PullRequest)
		sources[key]++
		out.Multiplicity = max(out.Multiplicity, sources[key])
	}
	return out
}

// TracedInstances is each job instance of report that took a runner, as trace placement reads it
// (capacity.TraceSet.Place), in the order the run started them: its repository, the recorded source
// job it stands for (the recorded job itself in recorded-schedule mode, the source of its intrinsic
// work in a simulated mode), the revision its run ran at, its start on the run's clock, where a
// cancel stopped it its effective stop, each wait its hold made (its job_wait_changed records: its
// start, its end, and each read with the count of jobs its run attempt had made ready by then), and
// each early post its check-post step made. A competing repository's recorded job, which plays no
// attempt of the run's own, and a job of a repository keep does not name are left out; a nil keep
// names every repository.
func TracedInstances(report *sim.CapacityReport, keep map[string]bool) []capacity.TracedInstance {
	revisions := map[string]string{}
	started := map[string]int{}
	attempts := map[string]string{}
	ready := map[string]int{}
	var out []capacity.TracedInstance
	for _, ev := range report.Events {
		switch {
		case ev.Run != nil && (ev.Kind == sim.EventWorkflowCreated || ev.Kind == sim.EventAttemptStarted):
			revisions[ev.Run.Attempt] = ev.Run.Revision
		case ev.Kind == sim.EventJobReady && ev.Job != nil && ev.Job.Attempt != "":
			ready[ev.Job.Attempt]++
		case ev.Kind == sim.EventJobWaitChanged && ev.Wait != nil:
			if i, held := started[ev.Wait.Instance]; held {
				out[i].Waits = waitChanged(out[i].Waits, ev, ready[attempts[ev.Wait.Instance]])
			}
		case ev.Kind == sim.EventCheckReported && ev.Check != nil && ev.Check.Policy == policyEarlyPost:
			if i, held := started[ev.Check.Instance]; held {
				out[i].Posts = append(out[i].Posts, ev.At)
			}
		case ev.Job == nil || ev.Job.Attempt == "" || ev.Job.Source == nil || keep != nil && !keep[ev.Repo]:
		case ev.Kind == sim.EventJobStarted:
			started[ev.Job.Instance], attempts[ev.Job.Instance] = len(out), ev.Job.Attempt
			out = append(out, capacity.TracedInstance{Instance: ev.Job.Instance, Repository: ev.Repo, RunID: ev.Job.Source.RunID,
				RunAttempt: ev.Job.Source.RunAttempt, JobID: ev.Job.Source.JobID, Revision: revisions[ev.Job.Attempt], Start: ev.Job.StartedAt})
		case ev.Kind == sim.EventJobEnded:
			i, held := started[ev.Job.Instance]
			if !held || ev.Job.CancelClass == "" && ev.Job.Outcome != "cancelled" {
				continue
			}
			stop := ev.Job.EndedAt
			out[i].Stop = &stop
		}
	}
	return out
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

// Cancels is each run cancel report requested (run_cancel_requested), in the order the run made
// them: the repository, the attempt, the act of the cancellation policy that made it, why, when,
// and its effective stop, the latest stop its job_cancel_requested records give a job of the
// attempt (the request itself where they stop none).
func Cancels(report *sim.CapacityReport) []capacity.SimulatedCancel {
	var out []capacity.SimulatedCancel
	for _, ev := range report.Events {
		switch {
		case ev.Cancel == nil:
		case ev.Kind == sim.EventRunCancelRequested:
			out = append(out, capacity.SimulatedCancel{Repository: ev.Repo, Attempt: ev.Cancel.Attempt, Act: ev.Cancel.Rule, Reason: ev.Cancel.Reason,
				At: ev.Cancel.RequestAt, Stop: ev.Cancel.RequestAt})
		case ev.Kind == sim.EventJobCancelRequested:
			i := slices.IndexFunc(out, func(c capacity.SimulatedCancel) bool {
				return c.Repository == ev.Repo && c.Attempt == ev.Cancel.Attempt && c.At.Equal(ev.Cancel.RequestAt)
			})
			if i >= 0 && ev.Cancel.StopAt.After(out[i].Stop) {
				out[i].Stop = ev.Cancel.StopAt
			}
		}
	}
	return out
}
