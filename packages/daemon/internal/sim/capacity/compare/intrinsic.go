package compare

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// GroupIntrinsic is the group of a simulated stream's intrinsic work rows.
const GroupIntrinsic = "intrinsic work"

// Intrinsic is a simulated stream's intrinsic work group, one row for each job instance the stream
// started: its intrinsic time, its effective end less its start less each wait its job_wait_changed
// records model, against its source job's recorded time (completed_at less started_at) less the
// recorded span of each wait step of the source job's workflow revision that ran (task cr-jobs),
// computed here from the capacity input's raw jobs, steps and workflow files, never from the
// stream's own template fields. Any difference fails, above or below: a hold kept inside the
// intrinsic time and modeled again is above it, and a hold taken as intrinsic work with no wait
// modeled is the whole recorded time where a wait step ran. A cancelled instance, and one the stream
// leaves running at its end (held to the end), is checked as at most that value. An instance whose
// source job's raw time cannot be computed (its steps were not read, its wait steps are not known)
// is incomplete, named. A competing repository's recorded job does no simulated work and has no row.
func Intrinsic(in Inputs, s Stream) Group {
	g := Group{Name: GroupIntrinsic}
	for _, job := range s.Jobs {
		if job.Recorded || job.Started == nil {
			continue
		}
		class := fmt.Sprintf("intrinsic work of job instance %s of %s", job.Instance, job.Repository)
		if job.Source == nil {
			g.Rows = append(g.Rows, Row{Class: class, Unit: UnitNanoseconds, Verdict: VerdictIncomplete,
				Reason: "it names no recorded source job, so the recorded time its work stands for is not known"})
			continue
		}
		class += fmt.Sprintf(" (source job %d of run %d attempt %d)", job.Source.JobID, job.Source.RunID, job.Source.RunAttempt)
		end, atMost, bound := s.End, true, "it was running at the stream's end"
		if job.Ended != nil {
			end, atMost, bound = *job.Ended, job.CancelClass != "" || job.Outcome == "cancelled", "it was cancelled"
		}
		at, waited := end.Sub(*job.Started), modeledWaits(job, end)
		replayed := new(int64(at - waited))
		recorded, why := recordedIntrinsic(in, job.Repository, *job.Source)
		var want *int64
		if why == "" {
			want = new(int64(recorded))
		}
		row := valueRow(class, UnitNanoseconds, want, replayed)
		modeled := fmt.Sprintf("its effective end less its start, %s, less its modeled waits, %s, is %s", at, waited, time.Duration(*replayed))
		switch {
		case why != "":
			row.Verdict, row.Reason = VerdictIncomplete, why
		case atMost && *row.Difference <= 0:
			row.Verdict, row.Reason = VerdictPass, bound+", so its intrinsic time is held to at most its source's"
		case atMost:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("%s, and %s, above its source job's %s", bound, modeled, recorded)
		case *row.Difference == 0:
			row.Verdict = VerdictPass
		case *row.Difference > 0:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("%s, above its source job's recorded time less its wait steps, %s: a recorded hold kept inside its intrinsic time", modeled,
				recorded)
		default:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("%s, below its source job's recorded time less its wait steps, %s", modeled, recorded)
		}
		g.Rows = append(g.Rows, row)
	}
	g.settle()
	return g
}

// modeledWaits is the length of each state-dependent wait a job instance's job_wait_changed records
// model up to end: from the record that first names a wait step, which begins its wait, to the first
// later record of that step that waits no more, or to end where none does.
func modeledWaits(job StreamJob, end time.Time) time.Duration {
	var total time.Duration
	begun := map[string]time.Time{}
	over := map[string]bool{}
	for _, w := range job.Waits {
		start, held := begun[w.Reason]
		switch {
		case over[w.Reason]:
		case !held:
			begun[w.Reason] = w.At
			if !w.Waiting {
				over[w.Reason] = true
			}
		case !w.Waiting:
			stop := w.At
			if stop.After(end) {
				stop = end
			}
			total += stop.Sub(start)
			over[w.Reason] = true
		}
	}
	for reason, start := range begun {
		if !over[reason] && end.After(start) {
			total += end.Sub(start)
		}
	}
	return total
}

// recordedIntrinsic is the intrinsic time of a source job as the record gives it: its recorded time
// less the recorded span of each of its wait steps that ran, the steps named by its run's workflow at
// the run's exact workflow revision, as the capacity input's selection facts prove it; a wait step
// skipped, or never started, takes nothing out. Where that time cannot be computed it answers why:
// the job is not in the capacity input, took no runner or has no recorded time, its steps were not
// read, its run's workflow revision or file is not known where that workflow has a wait step, or a
// wait step ran with no recorded times.
func recordedIntrinsic(in Inputs, repository string, source sim.JobSource) (time.Duration, string) {
	job := fmt.Sprintf("job %d of %s run %d attempt %d", source.JobID, repository, source.RunID, source.RunAttempt)
	subject := "its source " + job
	r := in.Capacity.Repositories[repository]
	if r == nil {
		return 0, "the capacity input holds no record of " + repository
	}
	i := slices.IndexFunc(r.Runs, func(run raw.Run) bool { return run.ID == source.RunID })
	j := slices.IndexFunc(r.Jobs[source.RunID], func(job raw.Job) bool { return job.ID == source.JobID && job.Attempt == source.RunAttempt })
	if i < 0 || j < 0 {
		return 0, "the capacity input holds no " + job
	}
	run, recorded := r.Runs[i], r.Jobs[source.RunID][j]
	switch {
	case len(recorded.Steps) == 0:
		return 0, fmt.Sprintf("the capacity input holds no steps of %s: its steps were not read, so the recorded span of its wait steps is not known", subject)
	case !recorded.Ran():
		return 0, fmt.Sprintf("%s took no runner, so it records no work", subject)
	case recorded.Started == nil || recorded.Completed == nil || recorded.Completed.Before(*recorded.Started):
		return 0, fmt.Sprintf("%s has no recorded time", subject)
	}
	names, why := waitStepNamesOf(in, repository, run)
	if why != "" {
		return 0, fmt.Sprintf("the wait steps of %s are not known: %s", subject, why)
	}
	d := recorded.Completed.Sub(*recorded.Started)
	for _, step := range recorded.Steps {
		skipped := step.Conclusion != nil && *step.Conclusion == "skipped"
		ran := step.Status == "completed" || step.Status == "in_progress" || step.Started != nil
		if !slices.Contains(names, step.Name) || skipped || !ran {
			continue
		}
		if !step.Timed() {
			return 0, fmt.Sprintf("%s ran its wait step %q with no recorded times", subject, step.Name)
		}
		d -= step.Completed.Sub(*step.Started)
	}
	return d, ""
}

// waitStepNamesOf is the name of each wait step (capacity.WaitSteps) the workflow of run holds at
// the run's exact workflow revision, as its jobs name the step that runs the wait step's script, or
// why they are not known: none where no wait step is of that workflow.
func waitStepNamesOf(in Inputs, repository string, run raw.Run) ([]string, string) {
	if !slices.ContainsFunc(capacity.WaitSteps, func(step capacity.WaitStep) bool { return step.Workflow == run.Path }) {
		return nil, ""
	}
	revision := ""
	if facts := in.Capacity.Selection[repository]; facts != nil {
		for _, p := range facts.Provenance {
			if p.Run == run.ID && p.Status == selection.Exact && p.WorkflowRevision != nil {
				revision = p.WorkflowRevision.Commit
			}
		}
	}
	if revision == "" {
		return nil, fmt.Sprintf("the capacity input proves no exact workflow revision of run %d, whose workflow %s has a wait step", run.ID, run.Path)
	}
	data, err := selection.SourceFiles(in.Capacity.Repositories[repository].Sources).Workflow(repository, run.Path, revision)
	if err != nil {
		return nil, err.Error()
	}
	w, err := selection.ParseWorkflow(run.Path, data)
	if err != nil {
		return nil, fmt.Sprintf("%s at %s: %v", run.Path, revision, err)
	}
	return capacity.WaitStepNames(w), ""
}
