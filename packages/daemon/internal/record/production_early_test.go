package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnEarlyMergesLookHoldsWhileAnotherTaskWorks(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "LEGION-208", Phase: phase.Implementing, Status: "in_progress", Generation: 2}
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	look := supervise.CheckLook{Look: 1, OpenedAt: at}
	for _, tc := range []struct {
		name       string
		task       string
		generation uint64
		want       bool
	}{
		{"the current generation's merged task", "a", 2, true},
		{"a task of an earlier generation", "a", 1, false},
		{"a check with no task", "", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "the-current-look"
			check := ProductionCheck{Issue: issue.Key, Generation: tc.generation, OpenedGeneration: tc.generation,
				Task: tc.task, Repo: "acme/widgets", Number: 21, MergeSHA: "merge-21", OpenedAt: at,
				Looks: 1, LookOpen: true, LookID: id, LookIDLook: 1, LookIDOpenedAt: at}
			if got := LookHolds(&issue, &check, look, id); got != tc.want {
				t.Fatalf("look holds = %t, want %t: %s", got, tc.want, WhyLookDoesNotHold(&issue, &check, look, id))
			}
			if LookHolds(&issue, &check, look, "another-look") {
				t.Fatal("the worker of another look can take the early merge's check")
			}
		})
	}
}
