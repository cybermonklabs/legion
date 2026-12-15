package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// recoverLateCounts is the boot's pass over the late counts a stop between a launch's final-totals
// write and the count of it left waiting (workflow.(*Engine).CountStoredFinals): the triggered
// pass (CountLateFinal) and the stale drop reach such a count only when a later final of its agent
// is kept, which a launch that already ended never sends again. It runs after the boot's replays,
// under the lock every fact takes, so a step end that is itself replaying either reads the final
// totals or kept its count before this reads it, and it is bounded by the boot's own budget.
func (w *workflowRuntime) recoverLateCounts(ctx context.Context, budget time.Duration) error {
	if w.engine == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return store.Transact(bounded, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		return w.engine.CountStoredFinals(ctx, tx)
	})
}
