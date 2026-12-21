package workflow

import (
	"slices"
	"testing"
)

// The reruns the core holds are in line order whatever order they reach it in (CHECK's S3OnMain
// item C3): joinReruns, which every write of a task's reruns goes through, walks the task's line, so
// a loaded order, a stale list in another order, or a place named twice comes out as places of the
// line in its order, each once. The record keeps that order (record's TestATasksRerunsKeepLineOrder).
func TestJoinedRerunsAreInLineOrder(t *testing.T) {
	t.Parallel()
	five := Task{ID: "a", Line: make([]LineStep, 5)}
	for _, c := range []struct {
		name   string
		reruns []int64
		stale  []int64
		want   []int64
	}{
		{name: "stale places before the reruns", reruns: []int64{4}, stale: []int64{3, 2}, want: []int64{2, 3, 4}},
		{name: "reruns loaded out of order", reruns: []int64{5, 3}, want: []int64{3, 5}},
		{name: "a place named on both sides", reruns: []int64{3, 2}, stale: []int64{3}, want: []int64{2, 3}},
		{name: "a place beyond the line", reruns: []int64{2}, stale: []int64{9}, want: []int64{2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			task := five
			task.Reruns = c.reruns
			if got := joinReruns(task, c.stale); !slices.Equal(got, c.want) {
				t.Errorf("joinReruns of reruns %v and stale %v = %v, want %v", c.reruns, c.stale, got, c.want)
			}
		})
	}
}
