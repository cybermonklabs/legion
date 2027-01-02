package issuekit

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestPositionalTaskDoneAt(t *testing.T) {
	t.Parallel()
	at := func(minutes int) *time.Time {
		return new(time.Unix(int64(minutes)*60, 0).UTC())
	}
	passed := func(minutes int) model.StepRecord {
		return model.StepRecord{Kind: workflowstore.StepKindMerge, Result: workflowstore.ResultPassed, EndedAt: at(minutes)}
	}
	step := func(minutes int) model.StepRecord {
		return model.StepRecord{Kind: workflowstore.StepKindStep, StartedAt: at(minutes)}
	}
	failed := model.StepRecord{Kind: workflowstore.StepKindMerge, Result: workflowstore.ResultFailed, StartedAt: at(12), EndedAt: at(14)}
	stopped := model.StepRecord{Kind: workflowstore.StepKindMerge, Result: workflowstore.ResultStopped, EndedAt: at(16)}
	undated := model.StepRecord{Kind: workflowstore.StepKindMerge, Result: workflowstore.ResultPassed}
	retro := model.StepRecord{Kind: workflowstore.StepKindRetro, StartedAt: at(13)}

	for _, tc := range []struct {
		name  string
		steps []model.StepRecord
		want  *time.Time
	}{
		{"failed and stopped merges do not finish the task", []model.StepRecord{failed, stopped}, nil},
		{"a passing merge without an end does not replace a dated merge", []model.StepRecord{passed(10), undated}, at(10)},
		{"latest passed merge regardless of record order", []model.StepRecord{passed(6), passed(10), passed(8)}, at(10)},
		{"later merge and retro records do not reopen work", []model.StepRecord{passed(10), failed, retro}, at(10)},
		{"a step at the merge end does not reopen work", []model.StepRecord{passed(10), step(10)}, at(10)},
		{"a step started after the merge reopens work", []model.StepRecord{step(11), passed(10)}, nil},
		{"a later passing merge finishes reopened work", []model.StepRecord{passed(10), step(11), passed(12)}, at(12)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *time.Time
			if pass := positionalTaskPass(tc.steps); pass != nil {
				got = pass.EndedAt
			}
			if (got == nil) != (tc.want == nil) || got != nil && !got.Equal(*tc.want) {
				t.Errorf("positional completion = %v, want %v", got, tc.want)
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
