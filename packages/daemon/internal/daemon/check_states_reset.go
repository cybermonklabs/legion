package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

type checkStatesReset struct {
	Earlier, Cursors int64
}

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
