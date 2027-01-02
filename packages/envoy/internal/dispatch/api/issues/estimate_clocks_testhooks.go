//go:build testhooks

package issues

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EstimateClockForTest is what the estimates hold of a task: its first start, and the start and the end of
// each run that ended.
type EstimateClockForTest struct {
	First time.Time
	Ended [][2]time.Time
}

// EstimateClocksForTest reads the clocks of the tasks of each issue.
func EstimateClocksForTest(ctx context.Context, q store.Queryer, project string, viewer model.Viewer, tasks map[string][]string, asOf time.Time) (map[string]map[string]EstimateClockForTest, error) {
	var keys []estimateTask
	for issue, named := range tasks {
		for _, task := range named {
			keys = append(keys, estimateTask{Issue: issue, Task: task})
		}
	}
	read, err := readEstimateClocks(ctx, q, project, viewer, keys, asOf)
	clocks := map[string]map[string]EstimateClockForTest{}
	for key, clock := range read {
		if clocks[key.Issue] == nil {
			clocks[key.Issue] = map[string]EstimateClockForTest{}
		}
		held := EstimateClockForTest{First: clock.first}
		for _, interval := range clock.ended {
			held.Ended = append(held.Ended, [2]time.Time{interval.start, interval.end})
		}
		clocks[key.Issue][key.Task] = held
	}
	return clocks, err
}
