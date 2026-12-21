package workflow

import (
	"slices"
	"strings"
	"testing"
)

func TestAlignPlanSteps(t *testing.T) {
	keys := func(line string) []PlanStepKey {
		var result []PlanStepKey
		for _, word := range strings.Fields(line) {
			role, key, _ := strings.Cut(word, ":")
			result = append(result, PlanStepKey{Role: role, Key: key})
		}
		return result
	}
	for _, tc := range []struct {
		name, old, next  string
		started, running []int
		want             []PlanStepPair
	}{
		{name: "empty"},
		{name: "all added", next: "a b", want: []PlanStepPair{{-1, 0}, {-1, 1}}},
		{name: "all removed", old: "a b", want: []PlanStepPair{{0, -1}, {1, -1}}},
		{name: "a different implementation role and an inserted reviewer", old: "implementer tester", next: "coder reviewer tester", running: []int{0},
			want: []PlanStepPair{{0, 0}, {-1, 1}, {1, 2}}},
		{name: "remove the open review, not the following tester", old: "coder reviewer tester", next: "coder tester", running: []int{1},
			want: []PlanStepPair{{0, 0}, {1, -1}, {2, 1}}},
		{name: "a key change takes effect at the next attempt", old: "a:k b", next: "a:m b", running: []int{0},
			want: []PlanStepPair{{0, 0}, {1, 1}}},
		{name: "running before completed in an LCS tie", old: "a b", next: "b a", started: []int{0}, running: []int{1},
			want: []PlanStepPair{{0, -1}, {1, 0}, {-1, 1}}},
		{name: "completed before unstarted in an LCS tie", old: "a b", next: "b a", started: []int{1},
			want: []PlanStepPair{{0, -1}, {1, 0}, {-1, 1}}},
		{name: "earliest old indices win before earliest new", old: "a b", next: "b a", want: []PlanStepPair{{-1, 0}, {0, 1}, {1, -1}}},
		{name: "earliest new indices when old indices are equal", old: "a", next: "a a", want: []PlanStepPair{{0, 0}, {-1, 1}}},
		{name: "repeated identical steps keep the running occurrence", old: "a:k a:k", next: "a:k", running: []int{1},
			want: []PlanStepPair{{0, -1}, {1, 0}}},
		{name: "same role different key is not an anchor", old: "a:k a:m", next: "a:m", running: []int{0},
			want: []PlanStepPair{{0, -1}, {1, 0}}},
		{name: "running preference does not shorten LCS", old: "a b c", next: "b c a", running: []int{0},
			want: []PlanStepPair{{0, -1}, {1, 0}, {2, 1}, {-1, 2}}},
		{name: "gap order is independent of which steps run", old: "a b c", next: "x", running: []int{1},
			want: []PlanStepPair{{0, 0}, {1, -1}, {2, -1}}},
		{name: "pair changes within each gap, not across anchors", old: "a b c d e", next: "b f g d",
			want: []PlanStepPair{{0, -1}, {1, 0}, {2, 1}, {-1, 2}, {3, 3}, {4, -1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before []OldPlanStep
			for i, step := range keys(tc.old) {
				before = append(before, OldPlanStep{PlanStepKey: step, Started: slices.Contains(tc.started, i), Running: slices.Contains(tc.running, i)})
			}
			if got := AlignPlanSteps(before, keys(tc.next)); !slices.Equal(got, tc.want) {
				t.Fatalf("align %q → %q: %v; want %v", tc.old, tc.next, got, tc.want)
			}
		})
	}
}
