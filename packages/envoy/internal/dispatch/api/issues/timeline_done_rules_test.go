package issues

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTimelineCompletionRules(t *testing.T) {
	t.Parallel()
	at := func(minutes int) *time.Time {
		return new(time.Unix(int64(minutes)*60, 0).UTC())
	}
	planned := func(steps ...string) timelinePlannedTask {
		return timelinePlannedTask{task: workflowstore.PlanTask{ID: "work", Steps: steps}, firstGeneration: 1, generation: 1}
	}
	run := func(place, attempt int, role, result string, started, ended *time.Time) model.StepRecord {
		return model.StepRecord{Kind: workflowstore.StepKindStep, Step: place, Attempt: attempt, Role: role, Generation: new(int64(1)),
			Result: result, StartedAt: started, EndedAt: ended}
	}
	merge := func(result string, started, ended *time.Time) model.StepRecord {
		return model.StepRecord{Kind: workflowstore.StepKindMerge, Result: result, StartedAt: started, EndedAt: ended}
	}
	passed, stopped := workflowstore.ResultPassed, workflowstore.ResultStopped
	implemented := run(1, 1, "implementer", passed, at(5), at(8))

	for _, tc := range []struct {
		name      string
		pass      workflowstore.RecordedStepPass
		visibleAt *time.Time
		plan      timelinePlannedTask
		runs      []model.StepRecord
		pulls     timelineTaskPulls
		closedAt  *time.Time
		done      bool
		doneAt    *time.Time
	}{
		{name: "a passed run finishes the task", plan: planned("implementer"), runs: []model.StepRecord{implemented}, done: true, doneAt: at(8)},
		{name: "a task whose newest run stopped stays not done", plan: planned("implementer"),
			runs: []model.StepRecord{implemented, run(1, 2, "implementer", stopped, at(9), at(10))}},
		{name: "a task whose newest run stopped stays not done when an older attempt passed after it started", plan: planned("implementer"),
			runs: []model.StepRecord{implemented, run(1, 2, "implementer", stopped, at(7), at(10))}},
		{name: "a merge that runs after the recorded pass leaves the task not done",
			pass: workflowstore.RecordedStepPass{RunID: "passed", At: at(8)},
			runs: []model.StepRecord{implemented, merge("", at(9), nil)}},
		{name: "the recorded pass stands when no run starts after it",
			pass: workflowstore.RecordedStepPass{RunID: "passed", At: at(8)}, runs: []model.StepRecord{implemented}, done: true, doneAt: at(8)},
		{name: "on a closed issue a done task keeps its merged pull request as done_at", plan: planned("implementer"),
			runs: []model.StepRecord{implemented}, pulls: timelineTaskPulls{associated: 1, settled: 1, merged: true, lastVisibleMerge: at(12)},
			closedAt: at(20), done: true, doneAt: at(12)},
		{name: "on a closed issue a done positional task keeps its own passed merge as done_at",
			pass: workflowstore.RecordedStepPass{RunID: "merged", At: at(12)}, visibleAt: at(12),
			runs: []model.StepRecord{merge(passed, at(9), at(12))}, closedAt: at(20), done: true, doneAt: at(12)},
		{name: "a step with an end and no start that stopped keeps the task open", plan: planned("implementer", "reviewer"),
			runs: []model.StepRecord{implemented, run(2, 1, "reviewer", stopped, nil, at(9))}},
		{name: "a step with an end and no start that passed finishes the task", plan: planned("implementer", "reviewer"),
			runs: []model.StepRecord{implemented, run(2, 1, "reviewer", passed, nil, at(9))}, done: true, doneAt: at(9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done, doneAt := timelineCompletion(tc.pass, tc.visibleAt, tc.plan, tc.runs, tc.runs, tc.pulls, tc.closedAt)
			if done != tc.done || (doneAt == nil) != (tc.doneAt == nil) || doneAt != nil && !doneAt.Equal(*tc.doneAt) {
				t.Errorf("done %t at %v, want %t at %v", done, doneAt, tc.done, tc.doneAt)
			}
		})
	}
}

func TestARunningMergeDoesNotFinishAPositionalTask(t *testing.T) {
	t.Parallel()
	started := time.Unix(600, 0).UTC()
	running := model.StepRecord{Kind: workflowstore.StepKindMerge, StartedAt: &started}
	if pass := positionalTaskPass([]model.StepRecord{running}); pass != nil {
		t.Errorf("a merge with no result and no end finished the task: %+v", pass)
	}
}
