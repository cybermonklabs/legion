package issues

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type timelineTaskPulls struct {
	associated, settled int
	merged              bool
	lastMerge           *time.Time
	lastVisibleMerge    *time.Time
}

func (pulls *timelineTaskPulls) record(pull timelinePullRequest, visible bool) {
	switch pull.State {
	case "closed":
		pulls.settled++
	case "merged":
		pulls.settled++
		pulls.merged = true
		pulls.lastMerge = latestTimelineTime(pulls.lastMerge, pull.MergedAt)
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

func timelineDoneAt(recorded *time.Time, roles []string, generation int64, steps []model.StepRecord, pulls timelineTaskPulls) *time.Time {
	if recorded != nil && !timelineRunStartedAfter(steps, *recorded) {
		return recorded
	}
	if pulls.associated != pulls.settled || pulls.associated != 0 && !pulls.merged {
		return nil
	}
	passed := timelinePlannedPass(roles, generation, steps)
	if passed == nil || timelineRunStartedAfter(steps, *latestTimelineTime(passed, pulls.lastMerge)) {
		return nil
	}
	return latestTimelineTime(passed, pulls.lastVisibleMerge)
}

func timelineRunStartedAfter(steps []model.StepRecord, at time.Time) bool {
	return slices.ContainsFunc(steps, func(step model.StepRecord) bool {
		return step.Kind != workflowstore.StepKindRetro && step.StartedAt != nil && step.StartedAt.After(at)
	})
}

func timelinePlannedPass(roles []string, generation int64, steps []model.StepRecord) *time.Time {
	var planned []string
	for _, joined := range roles {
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
		if step.Generation != generation || step.Kind != workflowstore.StepKindStep || place < 0 || place >= len(planned) || step.Role != planned[place] {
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
