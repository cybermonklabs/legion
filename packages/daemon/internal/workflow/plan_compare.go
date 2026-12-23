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

func (e *Engine) compareVersion(ctx context.Context, tx pgx.Tx, fact *intake.PlanGiven, given *givenVersion) (*intake.Refusal, error) {
	var err error
	var work issueWork
	if given.stored, err = e.store.Plan(ctx, tx, fact.Issue, fact.Generation); err != nil {
		return nil, err
	}
	judged := given.issue
	if given.released {
		released := *judged
		released.Tree = fact.Adopting
		judged = &released
	}
	if given.stored != nil && judged != nil && (!given.recorded || beforeItsWork(*judged)) {
		earlier, err := record.GivenByEarlierOwners(ctx, e.store, tx, given.stored.Version, *judged)
		if err != nil {
			return nil, err
		}
		if earlier && given.recorded {
			choice, err := e.selectFirstPlan(ctx, tx, judged, false, &work)
			if err != nil {
				return nil, err
			}
			if len(choice.kept) != 0 && choice.plan.Version.Generation == given.stored.Version.Generation {
				earlier = false
			}
		}
		if earlier {
			given.passedOver, given.stored = &given.stored.Version, nil
		}
	}
	if given.stored == nil {
		if judged != nil {
			if given.recorded && !beforeItsWork(*judged) {
				return intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans(judged.Key)}), nil
			}
			if refusal, err := e.firstPlanRefusal(ctx, tx, fact, judged, &work); err != nil || refusal != nil {
				return refusal, err
			}
		}
		if given.unattested = plan.Unattested(fact.Plan, e.cfg.Deployment); len(given.unattested) > 0 {
			return intake.PlanRefused(given.unattested), nil
		}
		return nil, nil
	}
	if given.taken = sameVersion(given.stored.Version, fact.Plan); given.taken {
		given.warned = plan.UnattestedKept(fact.Plan, e.cfg.Deployment, given.stored.StepTypes())
		if !given.recorded && judged != nil && !slices.Contains(given.stored.Version.Givers(), fact.GivenBy) {
			return e.firstPlanRefusal(ctx, tx, fact, judged, &work)
		}
		return nil, nil
	}
	if refusal := laterVersionRefusal(fact.Issue, given.stored.Version, fact.Plan); refusal != nil {
		return refusal, nil
	}
	if given.unread = !fact.Held.Reads(given.stored.Version); given.unread {
		return intake.PlanRefused([]plan.Refusal{intake.HeldPlanChanged(fact.Issue, fact.Held, given.stored.Version)}), nil
	}
	if !given.recorded && judged != nil {
		if refusal, err := e.firstPlanRefusal(ctx, tx, fact, judged, &work); err != nil || refusal != nil {
			return refusal, err
		}
	}
	held := heldPlan(given.stored, fact.Held)
	var keepErr error
	fact.Plan, given.taskDiff = plan.CompareTasks(held, fact.Plan, func(id string) bool {
		task, ok := given.stored.TaskOf(id)
		if !ok || keepErr != nil {
			return false
		}
		finished, reason, err := e.removalRefusal(ctx, tx, judged, fact, task, &work)
		keepErr = err
		return finished != nil || reason.Reason != ""
	})
	if keepErr != nil {
		return nil, keepErr
	}
	var refused []plan.Refusal
	for _, id := range given.taskDiff.Changed {
		task, ok := given.stored.TaskOf(id)
		if !ok {
			given.changed = append(given.changed, id)
			continue
		}
		if given.taskDiff.Removes(id) {
			finished, reason, err := e.removalRefusal(ctx, tx, judged, fact, task, &work)
			if err != nil {
				return nil, err
			}
			if finished != nil {
				return finished, nil
			}
			if reason.Reason != "" {
				refused = append(refused, reason)
			} else {
				given.changed = append(given.changed, id)
			}
			continue
		}
		state := task.State
		if refusal := intake.FinishedTask(fact.Issue, id, state, intake.ChangeOfTask); refusal != nil {
			return refusal, nil
		}
		if !state.RunningOrHeld() && state != record.TaskPassed {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, fact.Plan, id); refusal != nil && !e.definesRefusedRole(*fact, given.stored, task, held) {
			refused = append(refused, *refusal)
			continue
		}
		given.textOnly = append(given.textOnly, id)
	}
	stored := given.stored.StepTypes()
	kept := plan.StepTypes{}
	for task, types := range stored {
		if _, found := slices.BinarySearch(given.taskDiff.Changed, task); !found || slices.Contains(given.textOnly, task) {
			kept[task] = types
		}
	}
	unattested, warned := plan.UnattestedSince(fact.Plan, held, e.cfg.Deployment, stored, kept)
	given.warned = warned
	refused = append(refused, mergeMovedFromRunning(given.stored, fact.Plan, refused)...)
	refused = append(refused, mergeMovedToPassed(given.stored, fact.Plan, refused)...)
	if given.issue != nil {
		moved, err := e.startedTasksMoved(*given.issue, *fact, *given, refused)
		if err != nil {
			return nil, err
		}
		refused = append(refused, moved...)
	}
	if refused = append(refused, unattested...); len(refused) > 0 {
		given.unattested = unattested
		return intake.PlanRefused(refused), nil
	}
	return nil, nil
}

func mergeMovedFromRunning(stored *record.StoredPlan, next plan.Plan, refused []plan.Refusal) []plan.Refusal {
	merging, ok := stored.MergingTask()
	if !ok || slices.ContainsFunc(refused, func(reason plan.Refusal) bool { return reason.Task == merging }) {
		return nil
	}
	if task, _ := stored.TaskOf(merging); !task.State.RunningOrHeld() && task.State != record.TaskPassed {
		return nil
	}
	var needers []string
	for _, task := range next.Tasks {
		if slices.Contains(task.Needs, merging) {
			needers = append(needers, task.ID)
		}
	}
	if len(needers) == 0 {
		return nil
	}
	slices.Sort(needers)
	return []plan.Refusal{intake.MergeMovedFromRunningTask(merging, needers)}
}

func mergeMovedToPassed(stored *record.StoredPlan, next plan.Plan, refused []plan.Refusal) []plan.Refusal {
	sinks := plan.Sinks(next.Tasks)
	if len(sinks) != 1 || slices.ContainsFunc(refused, func(reason plan.Refusal) bool { return reason.Task == sinks[0] }) {
		return nil
	}
	if merging, ok := stored.MergingTask(); ok && merging == sinks[0] {
		return nil
	}
	if task, ok := stored.TaskOf(sinks[0]); !ok || !task.State.StepsPassed() {
		return nil
	}
	return []plan.Refusal{intake.MergeMovedToPassedTask(sinks[0])}
}

func (e *Engine) definesRefusedRole(fact intake.PlanGiven, stored *record.StoredPlan, task record.PlanTask, held plan.Plan) bool {
	if task.State != record.TaskRunning {
		return false
	}
	merging, _ := stored.MergingTask()
	w := walkOfTask(fact.Issue, stored, task, merging)
	_, role, lost := w.lostWork(w.Place, e.cfg.Deployment)
	if !lost {
		return false
	}
	w.Roles = roleRows(fact)
	if _, _, still := w.lostWork(w.Place, e.cfg.Deployment); still {
		return false
	}
	named := func(r plan.PlanRole) bool { return r.Name == role }
	kept := fact.Plan
	kept.Roles = slices.DeleteFunc(slices.Clone(fact.Plan.Roles), named)
	if i := slices.IndexFunc(held.Roles, named); i >= 0 {
		kept.Roles = append(kept.Roles, held.Roles[i])
	}
	return plan.RunningChange(held, kept, task.Task) == nil
}

func (e *Engine) startedTasksMoved(issue record.Issue, fact intake.PlanGiven, given givenVersion, refused []plan.Refusal) ([]plan.Refusal, error) {
	var started []record.PlanTask
	for _, task := range given.stored.Tasks {
		if (task.State.RunningOrHeld() || task.State == record.TaskPassed) && !slices.ContainsFunc(refused, func(r plan.Refusal) bool { return r.Task == task.Task }) {
			started = append(started, task)
		}
	}
	if len(started) == 0 {
		return nil, nil
	}
	_, tasks, steps := givenRows(fact, given, e.cfg.DefaultSteps, e.cfg.Deployment, e.now())
	next := record.StoredPlan{Tasks: tasks, Steps: make(map[string][]record.PlanStep, len(tasks))}
	for i, task := range next.Tasks {
		if before, ok := given.stored.TaskOf(task.Task); ok {
			next.Tasks[i].Branch = before.Branch
		}
	}
	for _, step := range steps {
		next.Steps[step.Task] = append(next.Steps[step.Task], step)
	}
	var reasons []plan.Refusal
	for _, task := range started {
		before, err := given.stored.BaseOf(issue, task.Task)
		if err != nil {
			return nil, err
		}
		after, err := next.BaseOf(issue, task.Task)
		if err != nil {
			return nil, err
		}
		if before != after {
			reasons = append(reasons, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"task %s has started on the base %s, and this version would base it on %s: stop it with stop_task before you change its base.",
				task.Task, before, after)})
			continue
		}
		from, _ := record.StepOfPlace(given.stored.Steps[task.Task], task.Place)
		to, _ := record.StepOfPlace(next.Steps[task.Task], task.Place)
		if from.Agent != to.Agent {
			reasons = append(reasons, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"task %s runs its %s as the agent %s, and this version would run it as the agent %s: stop it with stop_task before you change which agent runs it.",
				task.Task, placeWords(task.Place), from.Agent, to.Agent)})
		}
	}
	return reasons, nil
}

func sameVersion(held record.PlanVersion, next plan.Plan) bool {
	return held.ArtifactID != "" && held.ArtifactID == next.ArtifactID && held.Version == next.Version
}

func laterVersionRefusal(issue string, held record.PlanVersion, next plan.Plan) *intake.Refusal {
	if held.ArtifactID != "" && next.ArtifactID != held.ArtifactID {
		return intake.PlanDocumentChanged(issue, held.ArtifactID)
	}
	if next.Version <= held.Version {
		return intake.PlanVersionOld(issue, held.Version, next.Version)
	}
	return nil
}

func heldPlan(stored *record.StoredPlan, read intake.HeldPlan) plan.Plan {
	held := plan.Plan{ArtifactID: stored.Version.ArtifactID, Version: stored.Version.Version}
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		block := task.Block()
		if stored.Version.Source == record.PlanSourceDefault {
			block.BlockID = ""
		}
		if readBlock, ok := read.TaskOf(task.Task); ok {
			block.PartOf, block.ParentRef, block.Owner = readBlock.PartOf, readBlock.ParentRef, readBlock.Owner
			if stored.Version.Source == record.PlanSourceOwner && block.BlockID == "" {
				block.BlockID = readBlock.BlockID
			}
		}
		if !task.StepsByDefault {
			block.Steps = record.NamedSteps(stored.Steps[task.Task])
		}
		held.Tasks = append(held.Tasks, block)
	}
	held.Roles = record.PlanRoles(stored.Roles)
	return held
}
