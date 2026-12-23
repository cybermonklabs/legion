package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// checkStatesReset is what resetProjectCheckStatesCursors found and did: Earlier, the project's
// newest boot before this one where that boot is not marked as this release's with the workflow, 0
// where the project has no earlier boot or its newest is marked; and Cursors, how many issues'
// cursors it set back to 0.
type checkStatesReset struct {
	Earlier, Cursors int64
}

// resetProjectCheckStatesCursors sets the catch-up cursor of each of project's issues back to 0
// (issues.check_states_seq) where the project's newest boot before boot is not marked as a boot of
// this release with the workflow (daemon_boot.holds_state_serials), and marks boot as one, in one
// transaction. A boot of the release before raises those cursors past the state events it reads
// and holds no serial of them, so without the reset this boot's catch-up would read only the events
// after them, and a testing move on a test record with a serial would wait at its fence for serials
// no read finds. A boot of this release without the workflow, or one that failed before it marked
// itself, also leaves its row unmarked, and the boot after it reads the logs from the start again:
// that costs one fact transaction for each state event read and takes no state back, since a state
// and a head's set are kept only over a lower sequence. The project's hold keeps every other
// daemon of the project out meanwhile, so no boot of the release before raises a cursor between
// the read of the earlier boot and the catch-up.
func resetProjectCheckStatesCursors(ctx context.Context, pool store.TxPool, project string, boot int64) (checkStatesReset, error) {
	var reset checkStatesReset
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		reset = checkStatesReset{}
		var marked bool
		err := tx.QueryRow(ctx, `select id, coalesce(holds_state_serials, false) from daemon_boot where project = $1 and id < $2
			order by id desc limit 1`, project, boot).Scan(&reset.Earlier, &marked)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return fmt.Errorf("read the boot of %s before boot %d: %w", project, boot, err)
		case marked:
			reset.Earlier = 0
		default:
			tag, err := tx.Exec(ctx, `update issues set check_states_seq = 0 where project = $1 and check_states_seq > 0`, project)
			if err != nil {
				return fmt.Errorf("set the check states cursors of %s back to 0: %w", project, err)
			}
			reset.Cursors = tag.RowsAffected()
		}
		tag, err := tx.Exec(ctx, `update daemon_boot set holds_state_serials = true where id = $1 and project = $2`, boot, project)
		if err != nil {
			return fmt.Errorf("mark boot %d of %s as one that holds state serials: %w", boot, project, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("mark boot %d of %s as one that holds state serials: no such boot", boot, project)
		}
		return nil
	})
	return reset, err
}

// resetCheckStatesCursors runs the reset of the check states cursors (resetProjectCheckStatesCursors)
// for this boot's row (recordBoot), which openWorkflow runs once, after that row and before the
// catch-up of check states reads the cursors.
func (w *workflowRuntime) resetCheckStatesCursors(ctx context.Context) error {
	reset, err := resetProjectCheckStatesCursors(ctx, w.pool, w.dispatchProject, w.bootRecord)
	if err != nil {
		return err
	}
	if reset.Earlier != 0 {
		w.log.Info("legion workflow boot found that an earlier release, or this release without the workflow, booted since this release's last boot with it, and set the project's check states cursors back to 0",
			"earlierBoot", reset.Earlier, "boot", w.bootRecord, "cursorsReset", reset.Cursors)
	}
	return nil
}
