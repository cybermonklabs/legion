package capacity

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// JobTemplate is one recorded source job a simulated job instance can take its intrinsic work
// from: the job, its run and that run's attempt, as GitHub numbered them, its check name, its
// runner labels, its intrinsic duration (IntrinsicDuration) and its recorded steps placed on that
// intrinsic time. A replay draws one template of the instance's workflow, event, job, matrix leg
// and workload revision for it, never an average of several.
type JobTemplate struct {
	RunID      int64
	RunAttempt int
	JobID      int64
	Name       string
	Labels     []string
	Intrinsic  time.Duration
	Steps      []TemplateStep
}

// TemplateStep is one recorded step of a template, its start and end as offsets from the job's
// start on the job's intrinsic time: each wait step that ran ahead of it is taken out, and a wait
// step that ran stands at the moment it began, with no length, since the replay plays that wait as
// events of its own.
type TemplateStep struct {
	Name     string
	From, To time.Duration
}

// TemplateKey is what a template stands for: the repository, the workflow's path, the event and
// the workload revision of its run, and its check name, which carries its job key and matrix leg
// as GitHub renders them.
type TemplateKey struct {
	Repository string
	Workflow   string
	Event      string
	Revision   string
	Name       string
}

// TemplateOf is the template of a recorded job whose wait steps are named waitSteps: its
// intrinsic duration, IntrinsicDuration's, which refuses a job that took no runner, has no
// recorded time or ran a wait step with no recorded times, naming the job; and each of its steps
// with recorded times on that intrinsic time, clamped to it.
func TemplateOf(job raw.Job, waitSteps []string) (JobTemplate, error) {
	intrinsic, err := IntrinsicDuration(job, waitSteps)
	if err != nil {
		return JobTemplate{}, err
	}
	t := JobTemplate{RunID: job.RunID, RunAttempt: job.Attempt, JobID: job.ID, Name: job.Name,
		Labels: slices.Clone(job.Labels), Intrinsic: intrinsic}
	clamp := func(d time.Duration) time.Duration { return min(max(d, 0), intrinsic) }
	var waited time.Duration
	for _, step := range job.Steps {
		if !step.Timed() {
			continue
		}
		from := step.Started.Sub(*job.Started) - waited
		to := step.Completed.Sub(*job.Started) - waited
		if slices.Contains(waitSteps, step.Name) && (step.Conclusion == nil || *step.Conclusion != "skipped") {
			waited += step.Completed.Sub(*step.Started)
			to = from
		}
		t.Steps = append(t.Steps, TemplateStep{Name: step.Name, From: clamp(from), To: clamp(to)})
	}
	return t, nil
}

// WaitStepNames is the name of each wait step of WaitSteps that the workflow w holds, as its job
// names the step at w's revision: the step that runs the wait step's script (with its argument).
// A replay matches a recorded job's steps by these names.
func WaitStepNames(w *selection.Workflow) []string {
	var names []string
	for _, step := range WaitSteps {
		if step.Workflow != w.Path {
			continue
		}
		if name, held := WaitStepOf(step, w.Job(step.Job)); held {
			names = append(names, name)
		}
	}
	return names
}

// WaitStepOf is the name of the step of job, a job of the wait step's workflow, that runs the wait
// step's script with its argument, and false where job runs none (or is nil).
func WaitStepOf(step WaitStep, job *selection.Job) (string, bool) {
	if job == nil {
		return "", false
	}
	for _, s := range job.Steps {
		if runsScript(s.Run, step.Script, step.Argument) {
			return s.Name, true
		}
	}
	return "", false
}

// JobTemplates is every template the project repositories' recorded runs of in give: each job of
// every attempt of a run that ran and concluded success or failure, under the run's workflow
// revision as the input's selection facts place it (the placement of the runner and cancellation
// policies), with its run's wait steps named by the workflow at that revision (WaitStepNames). A
// job of a later attempt is a recorded source job of its workflow, job, matrix leg and revision as
// much as a first attempt's, and its template names its attempt. A cancelled job's time is its
// cancellation's, not its work's, so it gives no template, nor does a job that never took a
// runner. A job whose template TemplateOf refuses, and a job named as a wait step's job whose
// workflow at its revision the input does not hold, are named among the gaps, and give no
// template: a wait step's span is never left inside an intrinsic duration. Each key's templates
// are in the order of their run, attempt and job, so a draw among them stands from one read of the
// input to the next.
func JobTemplates(in Inputs) (map[TemplateKey][]JobTemplate, []PolicyGap, error) {
	placement, err := placeWorkload(in, selection.WorkloadHistorical)
	if err != nil {
		return nil, nil, err
	}
	out := map[TemplateKey][]JobTemplate{}
	gaps := []PolicyGap{}
	for _, repo := range projectRepositories(in) {
		r := in.Repositories[repo]
		files := selection.SourceFiles(r.Sources)
		for _, run := range r.Runs {
			revision, placed := placement.placed[repo][run.ID]
			if !placed {
				continue
			}
			waits, unread := waitStepsAt(files, repo, run.Path, revision)
			for _, job := range r.Jobs[run.ID] {
				if !job.Ran() || job.Conclusion == nil || (*job.Conclusion != "success" && *job.Conclusion != "failure") {
					continue
				}
				subject := fmt.Sprintf("job %d (%s) of run %d attempt %d", job.ID, job.Name, run.ID, job.Attempt)
				if unread != "" && slices.ContainsFunc(WaitSteps, func(s WaitStep) bool { return s.Workflow == run.Path && s.Job == job.Name }) {
					gaps = append(gaps, PolicyGap{Reason: unread, Repository: repo, Subject: subject})
					continue
				}
				t, err := TemplateOf(job, waits)
				if err != nil {
					gaps = append(gaps, PolicyGap{Reason: err.Error(), Repository: repo, Subject: subject})
					continue
				}
				key := TemplateKey{Repository: repo, Workflow: run.Path, Event: run.Event, Revision: revision, Name: job.Name}
				out[key] = append(out[key], t)
			}
		}
	}
	for _, key := range slices.Collect(maps.Keys(out)) {
		slices.SortFunc(out[key], func(a, b JobTemplate) int {
			return cmp.Or(cmp.Compare(a.RunID, b.RunID), cmp.Compare(a.RunAttempt, b.RunAttempt), cmp.Compare(a.JobID, b.JobID))
		})
	}
	slices.SortFunc(gaps, comparePolicyGaps)
	return out, gaps, nil
}

// waitStepsAt is the names of the wait steps of the workflow at path at revision, and, where
// WaitSteps names a step of that workflow and the input holds no readable file of it there, why
// those names are unknown.
func waitStepsAt(files selection.SourceFiles, repo, path, revision string) ([]string, string) {
	if !slices.ContainsFunc(WaitSteps, func(s WaitStep) bool { return s.Workflow == path }) {
		return nil, ""
	}
	data, err := files.Workflow(repo, path, revision)
	if err == nil {
		var w *selection.Workflow
		if w, err = selection.ParseWorkflow(path, data); err == nil {
			return WaitStepNames(w), ""
		}
	}
	return nil, fmt.Sprintf("its wait steps are unknown: %s at %s is unreadable: %s", path, revision, strings.TrimSpace(err.Error()))
}
