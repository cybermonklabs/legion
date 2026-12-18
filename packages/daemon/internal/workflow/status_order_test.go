package workflow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The review's two equal-second corrections and recurrence, through durable intake and receipt fences.
func TestAcceptedSameSecondStatusesReachIntakeInOrder(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{false, true} {
		for _, states := range [][]string{{"success", "failure"}, {"failure", "success"}, {"failure", "success", "failure"}} {
			t.Run(fmt.Sprintf("same=%t/%v", same, states), func(t *testing.T) {
				pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
				var first record.RoleMessage
				var old intake.PullRequestChecksProgress
				for i, state := range states {
					created := firstConflictRead.Add(time.Minute)
					if !same {
						created = created.Add(time.Duration(i) * time.Second)
					}
					var status intake.ProgressStatus
					if err := json.Unmarshal([]byte(fmt.Sprintf(`{"Context":"legacy","State":%q,"CreatedAt":%q,"ObservedAt":%d,"Failed":%t}`, state, created.Format(time.RFC3339), i+1, state != "success")), &status); err != nil {
						t.Fatal(err)
					}
					fact := progressOf(conflictHead, nil, status)
					if i == 0 {
						old = fact
					}
					result, err := intake.ApplyFact(t.Context(), pool, "github", fmt.Sprintf("status-order-%d", i), fact, readsAfter(time.Duration(i+1)*time.Minute))
					if err != nil || result.Refusal != nil || result.Duplicate {
						t.Fatalf("intake: %+v, %v", result, err)
					}
					want := 0
					if state != "success" {
						want = 1
					}
					if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != want {
						t.Fatalf("after %s: %d stalls, want %d: %+v", state, len(got), want, got)
					}
					if i == 0 && state == "failure" {
						first = onlyStallRow(t, pool)
					}
					if i == 1 && first.Stall != nil && stallStillOwed(t, pool, readsAfter(3*time.Minute), first) {
						t.Fatal("repaired failure's row is still deliverable")
					}
				}
				applyRefusingNothing(t, pool, readsAfter(5*time.Minute), old)
				want := 0
				if states[len(states)-1] != "success" {
					want = 1
				}
				if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != want {
					t.Fatalf("late older status changed current debt: %+v", got)
				}
			})
		}
	}
}
