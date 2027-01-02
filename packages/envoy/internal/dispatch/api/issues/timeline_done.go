package issues

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type timelineTaskPulls struct {
	associated, settled int
	merged              bool
	lastVisibleMerge    *time.Time
}

func (pulls *timelineTaskPulls) record(pull timelinePullRequest, visible bool) {
	switch pull.State {
	case "closed":
		pulls.settled++
	case "merged":
		pulls.settled++
		pulls.merged = true
		if visible {
			pulls.lastVisibleMerge = latestTimelineTime(pulls.lastVisibleMerge, pull.MergedAt)
		}
	}
}

func latestTimelineTime(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.After(*a) {
		return b
	}
	return a
}

func timelineCompletion(pass workflowstore.RecordedStepPass, visiblePassAt *time.Time, plan timelinePlannedTask, allRuns, visibleRuns []model.StepRecord, pulls timelineTaskPulls, issueClosedAt *time.Time) (bool, *time.Time) {
	recordedPassStands := pass.RunID != "" && (pass.At == nil || !timelineRunStartedAfter(allRuns, *pass.At))
	if !recordedPassStands {
		if pulls.associated != pulls.settled || pulls.associated != 0 && !pulls.merged {
			return false, nil
		}
		passed := timelinePlannedPass(plan, allRuns)
		if passed == nil || timelineRunStartedAfter(allRuns, *passed) {
			return false, nil
		}
	}
	if at := slices.IndexFunc(visibleRuns, func(step model.StepRecord) bool { return pass.RunID != "" && step.ID == pass.RunID }); visiblePassAt == nil && at >= 0 {
		visiblePassAt = visibleRuns[at].EndedAt
	}
	if visiblePassAt != nil && !timelineRunStartedAfter(visibleRuns, *visiblePassAt) {
		return true, visiblePassAt
	}
	return true, visibleTimelineDoneAt(visibleRuns, pulls.lastVisibleMerge, cmp.Or(pass.ClosedAt, issueClosedAt))
}

func visibleTimelineDoneAt(steps []model.StepRecord, mergedAt, closedAt *time.Time) *time.Time {
	var startedAt, passedAt *time.Time
	for _, step := range steps {
		if step.Kind == workflowstore.StepKindRetro {
			continue
		}
		startedAt = latestTimelineTime(startedAt, step.StartedAt)
		if step.Result == workflowstore.ResultPassed {
			passedAt = latestTimelineTime(passedAt, step.EndedAt)
		}
	}
	return latestTimelineTime(startedAt, cmp.Or(latestTimelineTime(passedAt, mergedAt), closedAt))
}

type timelinePlannedTask struct {
	task                        workflowstore.PlanTask
	firstGeneration, generation int64
}

func retainedTimelinePlanTasks(selected workflowstore.Plan, versions []workflowstore.MadePlan) map[string]timelinePlannedTask {
	tasks := make(map[string]timelinePlannedTask, len(selected.Tasks))
	for _, task := range selected.Tasks {
		tasks[task.ID] = timelinePlannedTask{task: task, firstGeneration: selected.Generation, generation: selected.Generation}
	}
	earlier := make(map[int64]workflowstore.MadePlan)
	for _, version := range versions {
		generation := version.Plan.Generation
		if version.Plan.Source == selected.Source && generation < selected.Generation && version.Made.After(earlier[generation].Made) {
			earlier[generation] = version
		}
	}
	for generation := selected.Generation - 1; generation > 0; generation-- {
		prior, held := earlier[generation]
		if !held {
			break
		}
		for _, task := range prior.Plan.Tasks {
			current, present := tasks[task.ID]
			if present && current.firstGeneration == generation+1 && current.task.TaskKey() == task.TaskKey() &&
				slices.Equal(current.task.Steps, task.Steps) {
				current.firstGeneration = generation
				tasks[task.ID] = current
			}
		}
	}
	return tasks
}

func timelineRunStartedAfter(steps []model.StepRecord, at time.Time) bool {
	return slices.ContainsFunc(steps, func(step model.StepRecord) bool {
		return step.Kind != workflowstore.StepKindRetro && step.StartedAt != nil && step.StartedAt.After(at)
	})
}

func timelinePlannedPass(plan timelinePlannedTask, steps []model.StepRecord) *time.Time {
	var planned []string
	for _, joined := range plan.task.Steps {
		for _, word := range workflowstore.JoinedSteps(joined) {
			role, _, _ := strings.Cut(word, ":")
			planned = append(planned, role)
		}
	}
	if len(planned) == 0 {
		return nil
	}
	newest := make([]*model.StepRecord, len(planned))
	for i := range steps {
		step := &steps[i]
		if step.Kind == workflowstore.StepKindRetro {
			continue
		}
		if step.EndedAt == nil {
			return nil
		}
		place := step.Step - 1
		if step.Generation == nil || *step.Generation < plan.firstGeneration || *step.Generation > plan.generation ||
			step.Kind != workflowstore.StepKindStep || place < 0 || place >= len(planned) || step.Role != planned[place] {
			continue
		}
		if prior := newest[place]; prior == nil || newerTimelineAttempt(step, prior) {
			newest[place] = step
		}
	}
	var passed *time.Time
	var work bool
	for _, step := range newest {
		if step == nil || step.Result != workflowstore.ResultPassed {
			return nil
		}
		work = work || workflowstore.StepPhase(step.Kind, step.Role, step.Type) != "plan"
		passed = latestTimelineTime(passed, step.EndedAt)
	}
	if !work {
		return nil
	}
	return passed
}

func newerTimelineAttempt(step, prior *model.StepRecord) bool {
	if step.StartedAt == nil && prior.StartedAt == nil {
		return step.Attempt > prior.Attempt
	}
	if step.StartedAt == nil {
		return false
	}
	if prior.StartedAt == nil || step.StartedAt.After(*prior.StartedAt) {
		return true
	}
	return step.StartedAt.Equal(*prior.StartedAt) && step.Attempt > prior.Attempt
}
