package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type firstPlanChoice struct {
	current *record.StoredPlan
	plan    *record.StoredPlan
	group   record.Assignment
	passed  []record.PlanVersion
	// refused is each plan of another generation that the first step's copy from its start may not
	// carry (record.CanCarryPlan): neither the plan the step walks nor one it keeps for its work, and
	// in no passed list, so its rows stay. Its version is told with the plans passed over
	// (applyFirstPlan).
	refused []record.PlanVersion
	kept    []plan.Refusal
}

// refuses says whether stored, a plan the first step of a run at generation would walk or keep for
// its work, is of another generation and may not be carried from its start (record.CanCarryPlan),
// and then keeps its version in c.refused.
func (c *firstPlanChoice) refuses(stored *record.StoredPlan, generation uint64) bool {
	if stored == nil || stored.Version.Generation == generation || record.CanCarryPlan(stored, false) {
		return false
	}
	c.refused = append(c.refused, stored.Version)
	return true
}

// selectFirstPlan makes the same choice for a first start and for a plan offered in its place.
// A plan waiting for release or re-entry has no rows in the generation that will run it yet. A
// plan of another generation that the first step's copy may not carry is neither chosen nor kept
// for its work (refuses).
func (e *Engine) selectFirstPlan(ctx context.Context, tx pgx.Tx, issue *record.Issue, pending bool, work *issueWork) (firstPlanChoice, error) {
	var choice firstPlanChoice
	var err error
	if choice.group, err = e.groupOf(ctx, tx, issue.Key); err != nil {
		return firstPlanChoice{}, err
	}
	if choice.passed, err = record.PlansOfEarlierOwners(ctx, e.store, tx, *issue); err != nil {
		return firstPlanChoice{}, err
	}
	if !pending {
		if choice.current, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return firstPlanChoice{}, err
		}
		choice.plan = choice.current
	}
	if choice.plan != nil && slices.ContainsFunc(choice.passed, func(v record.PlanVersion) bool { return v.Generation == choice.plan.Version.Generation }) {
		choice.plan = nil
	}
	defaultGroup := takesNoPlan(choice.group)
	if defaultGroup {
		owners, err := record.PlansOfOwners(ctx, e.store, tx, *issue)
		if err != nil {
			return firstPlanChoice{}, err
		}
		choice.passed = append(choice.passed, owners...)
		if choice.plan != nil && choice.plan.Version.Source == record.PlanSourceOwner {
			choice.plan = nil
		}
	} else if choice.plan == nil {
		if choice.plan, err = e.ownersPlanForFirstStep(ctx, tx, *issue); err != nil {
			return firstPlanChoice{}, err
		}
		if choice.refuses(choice.plan, issue.Generation) {
			choice.plan = nil
		}
	}
	if record.OnNextChange(*issue) || !slices.ContainsFunc(choice.passed, func(v record.PlanVersion) bool { return v.Generation != 0 }) {
		return choice, nil
	}
	if work.generation == 0 {
		generation := issue.Generation
		if pending {
			generation = 0
		}
		if *work, err = e.issueWorkOf(ctx, tx, issue, generation); err != nil {
			return firstPlanChoice{}, err
		}
	}
	// A pending generation-zero version owns no work. Among actual earlier plans, pass over each
	// whose work the selected plan keeps (keptWork names those with work), and prefer the newest
	// whose work it would omit. Where it keeps an earlier plan, which may not keep those ids, it
	// passes over no plan with work.
	var retained *record.StoredPlan
	var keptWork []uint64
	pass := choice.passed[:0]
	for _, version := range choice.passed {
		stored := choice.current
		if version.Generation == 0 {
			pass = append(pass, version)
			continue
		}
		if stored == nil || stored.Version.Generation != version.Generation {
			if stored, err = e.store.Plan(ctx, tx, issue.Key, version.Generation); err != nil {
				return firstPlanChoice{}, err
			}
		}
		if stored == nil {
			continue
		}
		var omitted []plan.Refusal
		var hasWork bool
		for _, task := range stored.Tasks {
			reason := work.refusal(task)
			if reason.Reason == "" {
				continue
			}
			hasWork = true
			if _, keeps := choice.plan.TaskOf(task.Task); defaultGroup || !keeps && (choice.plan != nil || task.Task != plan.DefaultTask) {
				omitted = append(omitted, reason)
			}
		}
		if len(omitted) != 0 && choice.refuses(stored, issue.Generation) {
			continue
		}
		if len(omitted) == 0 {
			pass = append(pass, version)
			if hasWork {
				keptWork = append(keptWork, version.Generation)
			}
		}
		if len(omitted) != 0 && (retained == nil || version.Generation > retained.Version.Generation) {
			retained, choice.kept = stored, omitted
		}
	}
	choice.passed = pass
	if retained != nil {
		choice.plan = retained
		// A plan already selected in this generation can itself hold work. Keep both plans'
		// records rather than replacing the selected one to carry the earlier plan.
		if choice.current != nil && work.hasCurrentWork(choice.current.Tasks) {
			choice.plan = choice.current
		}
		choice.passed = slices.DeleteFunc(choice.passed, func(version record.PlanVersion) bool {
			return version.Generation == choice.plan.Version.Generation || slices.Contains(keptWork, version.Generation)
		})
	}
	return choice, nil
}

func (w issueWork) hasCurrentWork(tasks []record.PlanTask) bool {
	for _, task := range tasks {
		if task.Generation != w.generation {
			continue
		}
		if task.Branch != "" || task.Place.Started() ||
			slices.ContainsFunc(w.prs, func(pr record.PullRequest) bool { return pr.Task == task.Task }) ||
			slices.ContainsFunc(w.runs, func(run record.Run) bool {
				return run.Ref.Generation() == task.Generation && run.Ref.Task().String() == task.Task
			}) {
			return true
		}
	}
	return false
}

// firstPlanRefusal checks the first plan against inherited work, even where the owner of the
// plan that left it can no longer give the plan that this run walks.
func (e *Engine) firstPlanRefusal(ctx context.Context, tx pgx.Tx, fact *intake.PlanGiven, issue *record.Issue, work *issueWork) (*intake.Refusal, error) {
	if record.OnNextChange(*issue) {
		return nil, nil
	}
	choice, err := e.selectFirstPlan(ctx, tx, issue, fact.Generation == 0, work)
	if err != nil {
		return nil, err
	}
	tasks := []record.PlanTask{{Issue: issue.Key, Task: plan.DefaultTask}}
	if choice.plan != nil {
		tasks = choice.plan.Tasks
	}
	if work.generation == 0 && (fact.Generation == 0 || fact.Generation > 1) {
		*work, err = e.issueWorkOf(ctx, tx, issue, fact.Generation)
		if err != nil {
			return nil, err
		}
	}
	if work.generation != 0 {
		seen := make(map[string]bool, len(tasks))
		for _, task := range tasks {
			seen[task.Task] = true
		}
		// The eligible plan may share its slice with another reader.
		tasks = work.appendUnlistedTasks(tasks[:len(tasks):len(tasks)], seen)
	}
	var refused []plan.Refusal
	for _, task := range tasks {
		if slices.ContainsFunc(fact.Plan.Tasks, func(next plan.Task) bool { return next.ID == task.Task }) {
			continue
		}
		reason, err := e.taskWorkRefusal(ctx, tx, issue, fact, task, work)
		if err != nil {
			return nil, err
		}
		if reason.Reason != "" {
			refused = append(refused, reason)
		}
	}
	if len(refused) > 0 {
		return intake.PlanRefused(refused), nil
	}
	return nil, nil
}

// removalRefusal is Legion's one answer to whether it refuses a version that removes task, a task
// of the plan in force, and why: TASK_DONE for a task that is done or left the workflow
// (intake.FinishedTask), a reason naming the task's implementation work where it has any
// (taskWorkRefusal), and a reason saying that it runs where it runs, is held or passed
// (plan.RunningTaskChanged, which plan.RunningChange gives for a removed task). It judges the task
// alone, whether or not the version names its id, so it also answers for a task a version replaces.
func (e *Engine) removalRefusal(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact *intake.PlanGiven, task record.PlanTask, work *issueWork) (*intake.Refusal, plan.Refusal, error) {
	if refusal := intake.FinishedTask(fact.Issue, task.Task, task.State, intake.ChangeOfTask); refusal != nil {
		return refusal, plan.Refusal{}, nil
	}
	reason, err := e.taskWorkRefusal(ctx, tx, issue, fact, task, work)
	if err != nil || reason.Reason != "" {
		return nil, reason, err
	}
	if task.State.RunningOrHeld() || task.State == record.TaskPassed {
		return nil, plan.RunningTaskChanged(task.Task), nil
	}
	return nil, plan.Refusal{}, nil
}

// taskWorkRefusal reads work only on the first task it judges, so a version that only edits or
// adds tasks reads no pull requests or runs.
func (e *Engine) taskWorkRefusal(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact *intake.PlanGiven, task record.PlanTask, work *issueWork) (plan.Refusal, error) {
	if issue == nil {
		return plan.Refusal{}, nil
	}
	if work.generation == 0 {
		var err error
		*work, err = e.issueWorkOf(ctx, tx, issue, fact.Generation)
		if err != nil {
			return plan.Refusal{}, err
		}
	}
	return work.refusal(task), nil
}

func (w issueWork) refusal(task record.PlanTask) plan.Refusal {
	if pieces := w.of(task); len(pieces) != 0 {
		return intake.TaskWorkRemoved(task.Task, pieces)
	}
	return plan.Refusal{}
}

// An issueWork with generation zero has not read the record yet.
type issueWork struct {
	generation uint64
	issue      *record.Issue
	prs        []record.PullRequest
	runs       []record.Run
	added      map[string]int
	earlier    []record.PlanTask
}

func (e *Engine) issueWorkOf(ctx context.Context, tx pgx.Tx, issue *record.Issue, generation uint64) (issueWork, error) {
	prs, err := e.store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return issueWork{}, err
	}
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return issueWork{}, err
	}
	// A plan waiting at generation zero is for a future run. The issue's recorded runs
	// are older than that run even if the release or re-entry has not advanced it yet.
	work := issueWork{generation: generation, issue: issue, prs: prs, runs: runs}
	if generation == 0 {
		work.generation = issue.Generation + 1
	} else if work.added, err = e.store.TasksAdded(ctx, tx, issue.Key, generation); err != nil {
		return issueWork{}, err
	}
	if work.generation > 1 {
		if work.earlier, err = e.store.EarlierPlanTasks(ctx, tx, issue.Key, work.generation); err != nil {
			return issueWork{}, err
		}
	}
	return work, nil
}

// GitHub keeps a branch and its commits after its pull request closes. An older daemon may have
// recorded a task's pull request on the issue's own branch without assigning the task a branch.
// A run from before the version that last added the ID belongs to the earlier use of that ID.
// A re-admission can keep unfinished work from an older run without carrying its task rows forward.
// Only the older step runs count: a retro can start after a merge, and neither makes a commit.
func (w issueWork) of(task record.PlanTask) []string {
	var work []string
	add := func(piece string) {
		if !slices.Contains(work, piece) {
			work = append(work, piece)
		}
	}
	current := task.Generation == w.generation
	if current && task.Branch != "" {
		add("the branch " + task.Branch)
	}
	for _, pr := range w.prs {
		if current && pr.Task == task.Task {
			add(fmt.Sprintf("pull request #%d", pr.Number))
		}
	}
	for _, run := range w.runs {
		if run.Ref.Task().String() != task.Task {
			continue
		}
		var at string
		switch generation := run.Ref.Generation(); {
		case generation == w.generation:
			if !current || run.PlanVersion < w.added[task.Task] {
				continue
			}
		case generation < w.generation && run.Ref.Place().Kind == record.PlaceStep && w.unmerged(run):
			at = fmt.Sprintf(" in generation %d", generation)
			if run.Branch != "" {
				add("the branch " + run.Branch)
				for _, pr := range w.prs {
					if pr.Branch == run.Branch && pr.State == record.PullRequestOpen {
						add(fmt.Sprintf("pull request #%d", pr.Number))
					}
				}
			}
		default:
			continue
		}
		if place := run.Ref.Place(); place.Kind == record.PlaceStep {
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
func (w issueWork) earlierEvidence(id string, add func(string)) {
	for tasks := w.earlier; len(tasks) > 0; {
		n := 1
		for n < len(tasks) && tasks[n].Generation == tasks[0].Generation {
			n++
		}
		prior := record.StoredPlan{Tasks: tasks[:n]}
		tasks = tasks[n:]
		task, found := prior.TaskOf(id)
		if !found || w.coveredByMerge(task) {
			continue
		}
		if task.Branch != "" {
			add("the branch " + task.Branch)
		}
		for _, pr := range w.prs {
			if pr.State != record.PullRequestOpen {
				continue
			}
			if name, ok := prior.TaskOfBranch(*w.issue, pr.Repo, pr.Branch); ok && name == id {
				add(fmt.Sprintf("pull request #%d", pr.Number))
			}
		}
	}
}

func (w issueWork) coveredByMerge(task record.PlanTask) bool {
	if !w.issue.Merge.Merged() {
		return false
	}
	var started bool
	for _, run := range w.runs {
		if run.Ref.Generation() != task.Generation || run.Ref.Task().String() != task.Task || run.Ref.Place().Kind != record.PlaceStep {
			continue
		}
		if w.unmerged(run) {
			return false
		}
		started = true
	}
	return started
}

func (w issueWork) appendUnlistedTasks(tasks []record.PlanTask, seen map[string]bool) []record.PlanTask {
	for _, task := range w.earlier {
		if !seen[task.Task] {
			seen[task.Task] = true
			tasks = append(tasks, task)
		}
	}
	for _, run := range w.runs {
		id := run.Ref.Task().String()
		if run.Ref.Generation() < w.generation && run.Ref.Place().Kind == record.PlaceStep && w.unmerged(run) && !seen[id] {
			seen[id] = true
			tasks = append(tasks, record.PlanTask{Issue: w.issue.Key, Task: id})
		}
	}
	return tasks
}

// If either time is missing, keep the work rather than assuming it merged.
func (w issueWork) unmerged(run record.Run) bool {
	return run.StartedAt.IsZero() || !w.issue.Merge.Merged() || !run.StartedAt.Before(w.issue.Merge.MergedAt)
}
