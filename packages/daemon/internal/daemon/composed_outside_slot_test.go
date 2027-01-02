package daemon

import (
	"fmt"
	"testing"
)

type composedOutsideSlot struct {
	ID                string  `json:"id"`
	TeamRun           string  `json:"team_run"`
	Key               string  `json:"key"`
	ReadinessRevision int64   `json:"readiness_revision"`
	Attempt           string  `json:"attempt"`
	Ready             bool    `json:"ready"`
	Role              string  `json:"role"`
	Serves            *string `json:"serves"`
	MergeOccurrence   *string `json:"merge_occurrence"`
}

func (seen composedOutsideSlot) movedSince(now composedOutsideSlot) string {
	switch {
	case now.Key != seen.Key:
		return fmt.Sprintf("the task is %s now", now.Key)
	case now.Attempt != "":
		return fmt.Sprintf("team run %s holds it with the attempt %s", now.TeamRun, now.Attempt)
	case !now.Ready:
		return "the task is not ready any more"
	case now.ReadinessRevision <= seen.ReadinessRevision:
		return fmt.Sprintf("its revision is %d, and was %d", now.ReadinessRevision, seen.ReadinessRevision)
	}
	return ""
}

func TestATakeIsRepeatedOnlyForANewerReadinessOfTheSameUnheldTask(t *testing.T) {
	t.Parallel()
	seen := composedOutsideSlot{ID: "unheld", Key: "ACME-1/plan-md#unheld@1", ReadinessRevision: 3, Ready: true}
	for name, tc := range map[string]struct {
		change func(*composedOutsideSlot)
		want   string
	}{
		"a newer readiness":  {change: func(now *composedOutsideSlot) { now.ReadinessRevision = 4 }},
		"the same readiness": {change: func(*composedOutsideSlot) {}, want: "its revision is 3, and was 3"},
		"another holder": {change: func(now *composedOutsideSlot) {
			now.ReadinessRevision, now.Attempt, now.TeamRun, now.Ready = 4, "attempt-1", "run-1", false
		}, want: "team run run-1 holds it with the attempt attempt-1"},
		"a task that is not ready": {change: func(now *composedOutsideSlot) { now.ReadinessRevision, now.Ready = 4, false }, want: "the task is not ready any more"},
		"another task":             {change: func(now *composedOutsideSlot) { now.ReadinessRevision, now.Key = 4, "ACME-1/plan-md#unheld@2" }, want: "the task is ACME-1/plan-md#unheld@2 now"},
	} {
		t.Run(name, func(t *testing.T) {
			now := seen
			tc.change(&now)
			if got := seen.movedSince(now); got != tc.want {
				t.Errorf("a take after this change is refused for %q, want %q", got, tc.want)
			}
		})
	}
}
