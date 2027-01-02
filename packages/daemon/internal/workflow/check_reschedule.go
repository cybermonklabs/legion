package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

// checkWakeRescheduled refuses each reschedule of a production check's wake: the daemon names no
// wake, since it starts no production look, and a check a release before SAMI-1 opened closes as
// not run.
func (e *Engine) checkWakeRescheduled(context.Context, pgx.Tx, intake.CheckWakeRescheduled) (intake.Result, error) {
	result := refused("CHECK_NOT_WAITING", "no production check waits for a wake: Legion starts no production look, and a check an earlier release opened closes as not run. This request changed nothing.")
	result.Unspent = true
	return result, nil
}
