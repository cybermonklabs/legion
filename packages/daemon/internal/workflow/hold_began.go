package workflow

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/jackc/pgx/v5"
)

// holdBegan records the engine's clock as the moment key's hold began (record.Hold.Since,
// record.Store.MarkHoldBegan), the time `legion state` and the tick's slots reading date a held
// holder's `stopped` by, in the transaction of the write that holds it, where that write moved the
// issue into held out of left, the phase the issue's record stood in before it. Four writes move an
// issue into held, and each calls it: a failed claim's hold (claimFailed), the stop of a task
// (stopTask: the owner's stop_task, and a failed step's stop with no step to take its work back), a
// parent's hold before its retro (holdBeforeRetro, through arrive) and the move of a task that
// leaves the issue held for another task's hold (arrive: a task's move to done while another task
// stands stopped, or held for a failed claim). So the row always dates the hold the issue stands
// in, and no hold reads the time of an older hold that ended, whose row is never deleted. A write
// out of a left that is held keeps an issue that was held already in held, as the stop of a task
// of an issue a failed claim holds does: its hold began when it went into held, so nothing is
// written and the hold keeps that moment. A copy read for one task of a plan stands where that
// task stands, not where the issue does, so claimFailed, stopTask and arrive read left from the
// record.
func (e *Engine) holdBegan(ctx context.Context, tx pgx.Tx, key string, left phase.Phase) error {
	if left == phase.Held {
		return nil
	}
	return e.store.MarkHoldBegan(ctx, tx, key, e.now())
}
