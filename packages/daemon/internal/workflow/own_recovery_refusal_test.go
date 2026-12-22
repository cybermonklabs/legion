package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The base overlay of TestTheDaemonRunsItsOwnRecovery does not include this file:
// the executor's typed refusal fact did not exist on that base.
func TestTheDaemonRunsItsOwnRecoveryRefusal(t *testing.T) {
	t.Parallel()
	t.Run("recovery refused", func(t *testing.T) {
		runWorkerRecoveryCase(t, workerRecoveryCase{fresh: true, afterQueued: refuseWorkerRecovery})
	})
}

func refuseWorkerRecovery(t *testing.T, pool *pgxpool.Pool, engine *Engine, failed supervise.Claim, row int64) {
	t.Helper()
	ctx := t.Context()
	refusal := intake.RecoveryRefused{Failed: intake.ClaimFailedOf(failed, supervise.Limits{}), Tree: failed.Tree, Refusal: "the phase did not restart"}
	apply := func(fact intake.RecoveryRefused) error {
		return store.TransactScoped(ctx, testpg.ForProject(pool), "settle the recovery refusal", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			ctx, settle := intake.OpenSettlers(ctx, engine)
			result, err := intake.ApplyHandlers(ctx, tx, fact, []intake.Handler{engine})
			if err != nil {
				return err
			}
			if result.Refusal != nil {
				return fmt.Errorf("apply recovery refusal: %+v", result.Refusal)
			}
			if _, err := tx.Exec(ctx, `delete from outbox where id = $1`, row); err != nil {
				return err
			}
			return settle(ctx, tx)
		})
	}
	staleLaunch, staleEntry := failed, failed
	staleLaunch.Generation--
	staleEntry.GivenEntry--
	for _, stale := range []supervise.Claim{staleLaunch, staleEntry} {
		wrong := refusal
		wrong.Failed = intake.ClaimFailedOf(stale, supervise.Limits{})
		if err := apply(wrong); err == nil || !strings.Contains(err.Error(), "no exact live failed worker") {
			t.Fatalf("refusal of launch %d entry %d: got %v, want rejection of a stale worker", stale.Generation, stale.GivenEntry, err)
		}
	}
	assertWorkerNotHeld(t, pool, failed.Issue)
	if id := assertWorkerRecoveryOutbox(t, pool, failed, true); id != row {
		t.Fatalf("the stale refusals changed the recovery row from %d to %d", row, id)
	}
	if err := apply(refusal); err != nil {
		t.Fatal(err)
	}
	assertWorkerNotHeld(t, pool, failed.Issue)
	if err := apply(refusal); err == nil || !strings.Contains(err.Error(), "no exact live failed worker") {
		t.Fatalf("replay of the refusal: got %v, want rejection of the worker's already-ended entry", err)
	}
	assertWorkerRecoveryOutbox(t, pool, failed, false)
	notices := noticesOfKind(t, pool, failed.Issue, "worker-died")
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, refusal.Refusal) {
		t.Fatalf("worker-died = %+v, want one with the effect's refusal %q", notices, refusal.Refusal)
	}
	assertCoreWorkerFailure(t, pool, failed, failed.GivenEntry, false)
}
