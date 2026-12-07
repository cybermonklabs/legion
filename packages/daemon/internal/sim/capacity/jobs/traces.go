package jobs

import (
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// TracedInstances is each job instance of report that took a runner, as trace placement reads it
// (capacity.TraceSet.Place), in the order the run started them: its repository, the recorded source
// job it stands for (the recorded job itself in recorded-schedule mode, the source of its intrinsic
// work in a simulated mode), the revision its run ran at, its start on the run's clock and, where a
// cancel stopped it, its effective stop. A competing repository's recorded job, which plays no
// attempt of the run's own, and a job of a repository keep does not name are left out; a nil keep
// names every repository.
func TracedInstances(report *sim.CapacityReport, keep map[string]bool) []capacity.TracedInstance {
	revisions := map[string]string{}
	started := map[string]int{}
	var out []capacity.TracedInstance
	for _, ev := range report.Events {
		switch {
		case ev.Run != nil && (ev.Kind == sim.EventWorkflowCreated || ev.Kind == sim.EventAttemptStarted):
			revisions[ev.Run.Attempt] = ev.Run.Revision
		case ev.Job == nil || ev.Job.Attempt == "" || ev.Job.Source == nil || keep != nil && !keep[ev.Repo]:
		case ev.Kind == sim.EventJobStarted:
			started[ev.Job.Instance] = len(out)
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
