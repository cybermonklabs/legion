package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestASettlementDoesNotChangeWhichReadConfirmsTheConflict(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, staleFirst := range []bool{true, false} {
		name := "newer read applied first"
		if staleFirst {
			name = "older read applied first"
		}
		t.Run(name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
			first := conflictingRead()
			first.ReadAt = firstConflictRead
			applyRefusingNothing(t, pool, readsAfter(0), first)
			if pr := recordedPR(t, pool, key); pr.ConflictRead == nil || pr.ConflictRead.Head != conflictHead || pr.ConflictingHead != "" {
				t.Fatalf("first read = %+v, confirmed conflict = %q; want the first read waiting", pr.ConflictRead, pr.ConflictingHead)
			}

			older, newer := conflictingRead(), conflictingRead()
			older.ReadAt = firstConflictRead.Add(conflictConfirmWait)
			newer.ReadAt = older.ReadAt.Add(2 * time.Second)
			settling := readsAfter(conflictConfirmWait + time.Second)
			applyRefusingNothing(t, pool, settling, settledRunsAt(conflictHead, 1, []record.AttemptRun{{Name: "ci", ID: 1}}, "ci"))

			firstApplied, lastApplied := newer, older
			if staleFirst {
				firstApplied, lastApplied = older, newer
			}
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait+3*time.Second), firstApplied)
			if pr := recordedPR(t, pool, key); pr.ConflictingHead != conflictHead || pr.ConflictRead != nil {
				t.Fatalf("after the first confirming answer, conflict = %q, pending = %+v; want %s confirmed", pr.ConflictingHead, pr.ConflictRead, conflictHead)
			}
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait+4*time.Second), lastApplied)
			pr := recordedPR(t, pool, key)
			if pr.HeadSHA != conflictHead || pr.ConflictingHead != conflictHead || !pr.StateReadAt.Equal(newer.ReadAt) {
				t.Fatalf("head = %s, conflict = %q, read at %s; want %s confirmed with the newer read at %s", pr.HeadSHA, pr.ConflictingHead, pr.StateReadAt, conflictHead, newer.ReadAt)
			}
			if len(pr.Failing) != 1 || pr.Failing[0] != "ci" {
				t.Fatalf("failed checks = %v, want [ci] after both conflict answers", pr.Failing)
			}
			assertPhase(t, pool, phase.Implementing)
		})
	}
}
