package activity_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/activityexperiment"
)

func TestEveryReaderGroupsTheStatesOfAnHourAlike(t *testing.T) {
	t.Parallel()
	states := map[string]int64{
		"model": 1, "tool_work": 2,
		"message_wait": 4, "parked": 8, "poll_loop": 16,
		"stalled":            32,
		"interrupted":        64,
		"outside_classifier": 128, "no_spans": 2048,
		"unknown_tool_kind": 256, "unknown_async": 512, "unknown_input": 4096, "a_state_no_reader_names": 1024,
	}
	want := activity.StateParts{Work: 1 + 2, Waiting: 4 + 8 + 16, Stalled: 32, Interrupted: 64, OutsideClassifier: 128 + 2048,
		Unknown: 256 + 512 + 4096 + 1024}
	readers := map[string]func(map[string]int64) activity.StateParts{
		"the shared grouping": activity.PartsOf,
		"the chart (view=hours)": func(states map[string]int64) activity.StateParts {
			return activity.IssueHour{States: states}.Parts()
		},
		"the experiment numbers (by=experiment)": activityexperiment.HourParts,
	}
	for name, parts := range readers {
		if got := parts(states); got != want {
			t.Errorf("%s groups the states of one hour as %+v, want %+v: work is model and tool_work alone, and "+
				"no_spans is outside_classifier, and unknown_tool_kind, unknown_async, unknown_input and a state no reader names are unknown", name, got, want)
		}
	}
}
