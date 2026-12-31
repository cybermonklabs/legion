package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAWorkerFailingAtEveryStartStopsAtTheLaunchFailureLimit(t *testing.T) {
	t.Parallel()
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
				before := issueRowVersion(t, pool, root.Key)
				applyFacts(t, pool, engine)(fmt.Sprintf("implementer-failed-%d", attempt),
					intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut, StartRow: int64(1000 + attempt)})
				if after := issueRowVersion(t, pool, root.Key); after != before {
					t.Fatalf("failure %d wrote the row of %s, want the loss recorded beside it", attempt, root.Key)
				}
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

			mustTake(t, "operator retry after the restart limit", applyFacts(t, pool, engine)("operator-retry",
				intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer}))
			if n := deliver(); n != 1 {
				t.Fatalf("the operator's retry delivered %d starts, want one", n)
			}
			now = now.Add(spacing)
			applyFacts(t, pool, engine)("implementer-failed-after-retry",
				intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut, StartRow: 1001 + launchFailureLimit})
			if n := deliver(); n != 0 {
				t.Fatalf("after the operator's retry failed, delivered %d automatic restarts, want none", n)
			}
			stopped := noticesOfKind(t, pool, root.Key, "worker-restarts-stopped")
			if len(stopped) != 2 {
				t.Fatalf("queued %d stop notices, want one at the limit and one after the retry failed", len(stopped))
			}
			want := fmt.Sprintf("ended at least %d times", launchFailureLimit)
			if !strings.Contains(stopped[1].Reason, want) {
				t.Fatalf("the stop notice after the operator's retry failed says %q, want it to contain %q", stopped[1].Reason, want)
			}
		})
	}
}

func issueRowVersion(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var version string
	if err := pool.QueryRow(t.Context(), "select xmin::text from issues where key = $1", key).Scan(&version); err != nil {
		t.Fatalf("read the version of the row of %s: %v", key, err)
	}
	return version
}
