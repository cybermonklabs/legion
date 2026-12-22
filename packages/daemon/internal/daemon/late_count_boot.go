package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// recoverLateCounts is the boot's pass over the late counts a stop between a launch's final-totals
// write and the count of it left waiting (workflow.(*Engine).CountStoredFinals): the triggered pass
// (CountLateFinal) runs CountStoredFinals over the whole project whenever any final of the project
// is kept, and an end that keeps a late count runs the stale drop. A count a launch that already
// ended left waiting is reached by neither unless some other final of the project later lands, so
// the boot sweeps the project once. It runs after the boot's replays, under the lock every fact
// takes, so a step end that is itself replaying either reads the final totals or kept its count
// before this reads it, and it is bounded by the boot's own budget. It takes the fact lock, so its
// connection counts in facts (pg.ClassFacts), as every fact's does.
func (w *workflowRuntime) recoverLateCounts(ctx context.Context, budget time.Duration) error {
	if w.engine == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(pg.InClass(ctx, pg.ClassFacts), budget)
	defer cancel()
	return store.Transact(bounded, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		return w.engine.CountStoredFinals(ctx, tx)
	})
}
