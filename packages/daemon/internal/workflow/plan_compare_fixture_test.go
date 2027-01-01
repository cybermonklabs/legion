package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/jackc/pgx/v5"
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
		if refused := historicalPreparationRefusals(fact.Plan, nil, nil); len(refused) > 0 {
			return intake.PlanRefused(refused), nil
		}
		return nil, nil
	}
	if given.taken = sameVersion(given.stored.Version, fact.Plan); given.taken {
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
		if !retextedAlone(held, fact.Plan, id) {
			given.nextAttempt = append(given.nextAttempt, id)
		}
		given.textOnly = append(given.textOnly, id)
	}
	refused = append(refused, historicalPreparationRefusals(fact.Plan, given.changed, given.stored.MergingTasks())...)
	if len(refused) > 0 {
		return intake.PlanRefused(refused), nil
	}
	return nil, nil
}

func retextedAlone(held, next plan.Plan, id string) bool {
	at := slices.IndexFunc(held.Tasks, func(t plan.Task) bool { return t.ID == id })
	to := slices.IndexFunc(next.Tasks, func(t plan.Task) bool { return t.ID == id })
	if at < 0 || to < 0 {
		return false
	}
	next.Tasks = slices.Clone(next.Tasks)
	was := held.Tasks[at]
	next.Tasks[to].Text, next.Tasks[to].Merges, next.Tasks[to].DoesNotMerge = was.Text, was.Merges, was.DoesNotMerge
	_, changes := plan.CompareTasks(held, next, nil)
	return !slices.Contains(changes.Changed, id)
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

func historicalPreparationRefusals(p plan.Plan, changed, previousMerges []string) []plan.Refusal {
	var refusals []plan.Refusal
	merging := plan.Merging(p.Tasks)
	for _, task := range p.Tasks {
		merges := slices.Contains(merging, task.ID)
		if changed != nil && (!merges || slices.Contains(previousMerges, task.ID)) {
			if _, ok := slices.BinarySearch(changed, task.ID); !ok {
				continue
			}
		}
		if reason := carriedPreparation(task.ID, task.Steps, merges, len(task.Needs), func(s plan.Step) plan.Step { return s }); reason != "" {
			refusals = append(refusals, plan.Refusal{Task: task.ID, Reason: reason})
		}
	}
	if len(refusals) <= plan.MostReasons {
		return refusals
	}
	return append(refusals[:plan.MostReasons], plan.Refusal{Reason: fmt.Sprintf(
		"Legion leaves out %d more of the steps that read a pull request before their task's step implementer: this answer names the first %d.",
		len(refusals)-plan.MostReasons, plan.MostReasons)})
}
