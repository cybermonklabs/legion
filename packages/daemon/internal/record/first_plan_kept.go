package record

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// TaskWork is a task of a plan an issue's first step would pass over, and the implementation work
// its record holds (IssueWork.Of).
type TaskWork struct {
	Task   string
	Pieces []string
}

// FirstPlanKeep holds the current plan, the plan the first step takes (nil for default steps),
// the versions it passes over and, where it keeps an earlier plan, the work it would otherwise omit.
type FirstPlanKeep struct {
	Current *StoredPlan
	Plan    *StoredPlan
	Passed  []PlanVersion
	Omitted []TaskWork
}

// KeepFirstPlan is the one rule by which an issue's first step keeps a plan it would pass over,
// so the workflow's first step (selectFirstPlan) and the admission pass's children-first read
// (firstPlanVersions) choose one first plan. It loads the selected version and the issue's current
// plan once (the current plan is absent for a pending first step). passed contains the versions
// the first step would otherwise replace. The first step keeps nothing on a next change or when it
// passes over no version above generation 0. Otherwise it keeps the newest passed plan whose work
// the selected plan would omit, or the current plan where its own generation's tasks already hold work. A
// passed plan whose tasks hold no work is passed over. So is one whose work sits only on task ids
// the selected plan keeps, where the step takes the selected plan: the work goes on under the same
// ids. Where it keeps a plan, which may not keep those ids, it passes over no plan with work. work
// is read on its first need (ReadIssueWork) and stays read for the caller.
func KeepFirstPlan(ctx context.Context, store Store, tx pgx.Tx, issue *Issue, pending, defaultGroup bool,
	version PlanVersion, passed []PlanVersion, work *IssueWork,
) (FirstPlanKeep, error) {
	var current, selected *StoredPlan
	var err error
	if !pending {
		current, err = store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return FirstPlanKeep{}, err
		}
	}
	if version.Source != "" {
		if current != nil && current.Version.Generation == version.Generation {
			selected = current
		} else if selected, err = store.Plan(ctx, tx, issue.Key, version.Generation); err != nil {
			return FirstPlanKeep{}, err
		}
	}
	keep := FirstPlanKeep{Current: current, Plan: selected, Passed: passed}
	if !canKeepFirstPlan(*issue, passed) {
		return keep, nil
	}
	if work.Generation == 0 {
		generation := issue.Generation
		if pending {
			generation = 0
		}
		if *work, err = ReadIssueWork(ctx, store, tx, issue, generation); err != nil {
			return FirstPlanKeep{}, err
		}
	}
	// A pending generation-zero version owns no work. Among actual earlier plans, pass over each
	// whose work the selected plan keeps (keptWork names those with work), and prefer the newest
	// whose work it would omit.
	var retained *StoredPlan
	var keptWork []uint64
	pass := passed[:0]
	for _, version := range passed {
		stored := current
		if version.Generation == 0 {
			pass = append(pass, version)
			continue
		}
		if stored == nil || stored.Version.Generation != version.Generation {
			if stored, err = store.Plan(ctx, tx, issue.Key, version.Generation); err != nil {
				return FirstPlanKeep{}, err
			}
		}
		if stored == nil {
			continue
		}
		var omitted []TaskWork
		var hasWork bool
		for _, task := range stored.Tasks {
			pieces := work.Of(task)
			if len(pieces) == 0 {
				continue
			}
			hasWork = true
			if _, keeps := selected.TaskOf(task.Task); defaultGroup || !keeps && (selected != nil || task.Task != plan.DefaultTask) {
				omitted = append(omitted, TaskWork{Task: task.Task, Pieces: pieces})
			}
		}
		if len(omitted) == 0 {
			pass = append(pass, version)
			if hasWork {
				keptWork = append(keptWork, version.Generation)
			}
		}
		if len(omitted) != 0 && (retained == nil || version.Generation > retained.Version.Generation) {
			retained, keep.Omitted = stored, omitted
		}
	}
	keep.Passed = pass
	if retained != nil {
		keep.Plan = retained
		// A plan already selected in this generation can itself hold work. Keep both plans'
		// records rather than replacing the selected one to carry the earlier plan.
		if current != nil && work.HasCurrentWork(current.Tasks) {
			keep.Plan = current
		}
		keep.Passed = slices.DeleteFunc(keep.Passed, func(version PlanVersion) bool {
			return version.Generation == keep.Plan.Version.Generation || slices.Contains(keptWork, version.Generation)
		})
	}
	return keep, nil
}

func canKeepFirstPlan(issue Issue, passed []PlanVersion) bool {
	return !OnNextChange(issue) && slices.ContainsFunc(passed, func(v PlanVersion) bool { return v.Generation != 0 })
}

func (w IssueWork) HasCurrentWork(tasks []PlanTask) bool {
	for _, task := range tasks {
		if task.Generation != w.Generation {
			continue
		}
		if task.Branch != "" || task.Place.Started() ||
			slices.ContainsFunc(w.PRs, func(pr PullRequest) bool { return pr.Task == task.Task }) ||
			slices.ContainsFunc(w.Runs, func(run Run) bool {
				return run.Ref.Generation() == task.Generation && run.Ref.Task().String() == task.Task
			}) {
			return true
		}
	}
	return false
}

// IssueWork is the implementation work an issue's record holds for a run of generation
// Generation (ReadIssueWork): its tasks' pull requests, its runs, the version that last added each
// task id and the plan tasks of earlier generations. One with Generation zero has not read the
// record yet. The workflow's refusal of a version that removes a task with work and the first
// step's kept plan (KeepFirstPlan) read it.
type IssueWork struct {
	Generation uint64
	Issue      *Issue
	PRs        []PullRequest
	Runs       []Run
	Added      map[string]int
	Earlier    []PlanTask
}

func ReadIssueWork(ctx context.Context, store Store, tx pgx.Tx, issue *Issue, generation uint64) (IssueWork, error) {
	prs, err := store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return IssueWork{}, err
	}
	runs, err := store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return IssueWork{}, err
	}
	// A plan waiting at generation zero is for a future run. The issue's recorded runs
	// are older than that run even if the release or re-entry has not advanced it yet.
	work := IssueWork{Generation: generation, Issue: issue, PRs: prs, Runs: runs}
	if generation == 0 {
		work.Generation = issue.Generation + 1
	} else if work.Added, err = store.TasksAdded(ctx, tx, issue.Key, generation); err != nil {
		return IssueWork{}, err
	}
	if work.Generation > 1 {
		if work.Earlier, err = store.EarlierPlanTasks(ctx, tx, issue.Key, work.Generation); err != nil {
			return IssueWork{}, err
		}
	}
	return work, nil
}

// GitHub keeps a branch and its commits after its pull request closes. An older daemon may have
// recorded a task's pull request on the issue's own branch without assigning the task a branch.
// A run from before the version that last added the ID belongs to the earlier use of that ID.
// A re-admission can keep unfinished work from an older run without carrying its task rows forward.
// Only the older step runs count: a retro can start after a merge, and neither makes a commit.
func (w IssueWork) Of(task PlanTask) []string {
	var work []string
	add := func(piece string) {
		if !slices.Contains(work, piece) {
			work = append(work, piece)
		}
	}
	current := task.Generation == w.Generation
	if current && task.Branch != "" {
		add("the branch " + task.Branch)
	}
	for _, pr := range w.PRs {
		if current && pr.Task == task.Task {
			add(fmt.Sprintf("pull request #%d", pr.Number))
		}
	}
	for _, run := range w.Runs {
		if run.Ref.Task().String() != task.Task {
			continue
		}
		var at string
		switch generation := run.Ref.Generation(); {
		case generation == w.Generation:
			if !current || run.PlanVersion < w.Added[task.Task] {
				continue
			}
		case generation < w.Generation && run.Ref.Place().Kind == PlaceStep && w.unmerged(run):
			at = fmt.Sprintf(" in generation %d", generation)
			if run.Branch != "" {
				add("the branch " + run.Branch)
				for _, pr := range w.PRs {
					if pr.Branch == run.Branch && pr.State == PullRequestOpen {
						add(fmt.Sprintf("pull request #%d", pr.Number))
					}
				}
			}
		default:
			continue
		}
		if place := run.Ref.Place(); place.Kind == PlaceStep {
			add(fmt.Sprintf("a run of step %d%s", place.Place, at))
		} else {
			add("a run of its " + place.Kind + at)
		}
	}
	w.earlierEvidence(task.Task, add)
	return work
}

// A task can hold a branch or pull request before its first step starts. Attribute a pull
// request against the plan that held its branch, not against the pending or replacement plan.
func (w IssueWork) earlierEvidence(id string, add func(string)) {
	for tasks := w.Earlier; len(tasks) > 0; {
		n := 1
		for n < len(tasks) && tasks[n].Generation == tasks[0].Generation {
			n++
		}
		prior := StoredPlan{Tasks: tasks[:n]}
		tasks = tasks[n:]
		task, found := prior.TaskOf(id)
		if !found || w.coveredByMerge(task) {
			continue
		}
		if task.Branch != "" {
			add("the branch " + task.Branch)
		}
		for _, pr := range w.PRs {
			if pr.State != PullRequestOpen {
				continue
			}
			if name, ok := prior.TaskOfBranch(*w.Issue, pr.Repo, pr.Branch); ok && name == id {
				add(fmt.Sprintf("pull request #%d", pr.Number))
			}
		}
	}
}

func (w IssueWork) coveredByMerge(task PlanTask) bool {
	if !w.Issue.Merge.Merged() {
		return false
	}
	var started bool
	for _, run := range w.Runs {
		if run.Ref.Generation() != task.Generation || run.Ref.Task().String() != task.Task || run.Ref.Place().Kind != PlaceStep {
			continue
		}
		if w.unmerged(run) {
			return false
		}
		started = true
	}
	return started
}

func (w IssueWork) AppendUnlistedTasks(tasks []PlanTask, seen map[string]bool) []PlanTask {
	for _, task := range w.Earlier {
		if !seen[task.Task] {
			seen[task.Task] = true
			tasks = append(tasks, task)
		}
	}
	for _, run := range w.Runs {
		id := run.Ref.Task().String()
		if run.Ref.Generation() < w.Generation && run.Ref.Place().Kind == PlaceStep && w.unmerged(run) && !seen[id] {
			seen[id] = true
			tasks = append(tasks, PlanTask{Issue: w.Issue.Key, Task: id})
		}
	}
	return tasks
}

// If either time is missing, keep the work rather than assuming it merged.
func (w IssueWork) unmerged(run Run) bool {
	return run.StartedAt.IsZero() || !w.Issue.Merge.Merged() || !run.StartedAt.Before(w.Issue.Merge.MergedAt)
}
