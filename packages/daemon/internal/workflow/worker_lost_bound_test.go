package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAWorkerFailingAtEveryStartStopsAtTheLaunchFailureLimit(t *testing.T) {
	t.Parallel()
	// Supervise can delay the next launch for an hour. The same run must reach the limit
	// whether its failures are close together or spread across that delay.
	for _, spacing := range []time.Duration{time.Minute, 61 * time.Minute} {
		t.Run(spacing.String(), func(t *testing.T) {
			t.Parallel()
			const launchFailureLimit = 3
			now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
			engine := returnEngine()
			engine.cfg.Clock = func() time.Time { return now }
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			// Finish the start rows as the outbox does after it hands the claim its task.
			deliver := func() int {
				t.Helper()
				n := 0
				for _, row := range issueOutboxOf(t, pool, root.Key, "supervise") {
					request := decodeSupervise(t, row)
					if request.Op != "start" || request.Role != claim.RoleImplementer {
						continue
					}
					n++
					id, owed := row.id, request.OwedEffect
					applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
						if _, err := tx.Exec(ctx, "delete from outbox where id = $1", id); err != nil {
							return err
						}
						return engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: root.Key, ID: id, OwedEffect: owed})
					})
				}
				return n
			}
			if n := deliver(); n != 1 {
				t.Fatalf("premise: the move into implementing queued %d starts of the implementer, want one", n)
			}
			for attempt := 1; attempt <= launchFailureLimit; attempt++ {
				now = now.Add(spacing)
				applyFacts(t, pool, engine)(fmt.Sprintf("implementer-failed-%d", attempt),
					intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut, StartRow: int64(1000 + attempt)})
				wantStarts, wantStopped := 1, 0
				if attempt == launchFailureLimit {
					wantStarts, wantStopped = 0, 1
				}
				if n := deliver(); n != wantStarts {
					t.Fatalf("after failure %d, delivered %d restarts, want %d", attempt, n, wantStarts)
				}
				if n := len(noticesOfKind(t, pool, root.Key, "worker-restarts-stopped")); n != wantStopped {
					t.Fatalf("after failure %d, queued %d stop notices, want %d", attempt, n, wantStopped)
				}
			}
		})
	}
}
