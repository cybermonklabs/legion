package workflow

import (
	"context"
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
	kept    []plan.Refusal
}

// version is the version of the plan the first step takes, and the zero version where it takes the
// project's default steps (takeFirstPlan).
func (c firstPlanChoice) version() record.PlanVersion {
	if c.plan == nil {
		return record.PlanVersion{}
	}
	return c.plan.Version
}

// selectFirstPlan makes the same choice for a first start and for a plan offered in its place.
// A plan waiting for release or re-entry has no rows in the generation that will run it yet.
func (e *Engine) selectFirstPlan(ctx context.Context, tx pgx.Tx, issue *record.Issue, pending bool, work *record.IssueWork) (firstPlanChoice, error) {
	var choice firstPlanChoice
	var err error
	if choice.group, err = e.groupOf(ctx, tx, issue.Key); err != nil {
		return firstPlanChoice{}, err
	}
	defaultGroup := choice.group.UsesDefaultPlan()
	// One read of the current version and the plans in force, each giver judged once, so the
	// selection, the deletions and the notices use the same ownership facts (record.FirstStepPlansOf).
	plans, err := record.FirstStepPlansOf(ctx, e.store, tx, *issue, defaultGroup)
	if err != nil {
		return firstPlanChoice{}, err
	}
	choice.passed = plans.EarlierOwners
	if defaultGroup {
		choice.passed = append(choice.passed, plans.Owners...)
	}
	selected := plans.Selected
	if pending {
		// The generation that will run a waiting plan holds none of its rows yet, so that
		// generation's current version takes no part in the choice.
		if selected, err = record.FirstPlanVersion(*issue, defaultGroup, record.PlanVersion{}, plans.Owners,
			func(record.PlanVersion) (bool, error) { return true, nil }); err != nil {
			return firstPlanChoice{}, err
		}
	} else if choice.current, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
		return firstPlanChoice{}, err
	}
	if selected.Source != "" {
		if choice.current != nil && choice.current.Version.Generation == selected.Generation {
			choice.plan = choice.current
		} else if choice.plan, err = e.store.Plan(ctx, tx, issue.Key, selected.Generation); err != nil {
			return firstPlanChoice{}, err
		}
	}
	keep, err := record.KeepFirstPlan(ctx, e.store, tx, issue, pending, defaultGroup, choice.current, choice.plan, choice.passed, work)
	if err != nil {
		return firstPlanChoice{}, err
	}
	choice.plan, choice.passed = keep.Plan, keep.Passed
	for _, omitted := range keep.Omitted {
		choice.kept = append(choice.kept, intake.TaskWorkRemoved(omitted.Task, omitted.Pieces))
	}
	return choice, nil
}

// firstPlanRefusal checks the first plan against inherited work, even where the owner of the
// plan that left it can no longer give the plan that this run walks.
func (e *Engine) firstPlanRefusal(ctx context.Context, tx pgx.Tx, fact *intake.PlanGiven, issue *record.Issue, work *record.IssueWork) (*intake.Refusal, error) {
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
	if work.Generation == 0 && (fact.Generation == 0 || fact.Generation > 1) {
		*work, err = record.ReadIssueWork(ctx, e.store, tx, issue, fact.Generation)
		if err != nil {
			return nil, err
		}
	}
	if work.Generation != 0 {
		seen := make(map[string]bool, len(tasks))
		for _, task := range tasks {
			seen[task.Task] = true
		}
		// The eligible plan may share its slice with another reader.
		tasks = work.AppendUnlistedTasks(tasks[:len(tasks):len(tasks)], seen)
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
func (e *Engine) removalRefusal(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact *intake.PlanGiven, task record.PlanTask, work *record.IssueWork) (*intake.Refusal, plan.Refusal, error) {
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
func (e *Engine) taskWorkRefusal(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact *intake.PlanGiven, task record.PlanTask, work *record.IssueWork) (plan.Refusal, error) {
	if issue == nil {
		return plan.Refusal{}, nil
	}
	if work.Generation == 0 {
		var err error
		*work, err = record.ReadIssueWork(ctx, e.store, tx, issue, fact.Generation)
		if err != nil {
			return plan.Refusal{}, err
		}
	}
	return workRefusal(*work, task), nil
}

// workRefusal is the refusal naming task's implementation work in w (record.IssueWork.Of), and
// the zero refusal where it holds none.
func workRefusal(w record.IssueWork, task record.PlanTask) plan.Refusal {
	if pieces := w.Of(task); len(pieces) != 0 {
		return intake.TaskWorkRemoved(task.Task, pieces)
	}
	return plan.Refusal{}
}
