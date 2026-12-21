package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Convert the old owner's instruction before the boot listing can admit the issue. The
// Dispatch move uses its own write identity, so retrying a boot cannot undo a later todo.
func (w *workflowRuntime) backlogLegacyOwnerStops(ctx context.Context) error {
	type stopped struct {
		issue, writeID string
		generation     int64
		current        bool
	}
	pending, err := store.ReadOnly(ctx, w.pool, "list legacy owner stops", func(ctx context.Context, tx pgx.Tx) ([]stopped, error) {
		rows, err := tx.Query(ctx, `select b.issue, b.write_id::text, b.generation, b.generation = i.generation
			from stopped_task_backlogs b join issues i on i.key = b.issue
			where i.project = $1 order by b.issue`, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (stopped, error) {
			var stop stopped
			err := row.Scan(&stop.issue, &stop.writeID, &stop.generation, &stop.current)
			return stop, err
		})
	})
	if err != nil {
		return err
	}
	for _, stop := range pending {
		if stop.current {
			issue, err := w.dispatch.IssueRow(ctx, stop.issue)
			if err != nil && !dispatch.Missing(err) {
				return fmt.Errorf("read %s before converting its old owner stop: %w", stop.issue, err)
			}
			if err == nil && !record.OutOfWorkflow(issue.Status) {
				if _, err := w.dispatch.SetStatusMarked(ctx, issue, "backlog", stop.writeID, 0); err != nil {
					var refusal *dispatch.Error
					if !errors.As(err, &refusal) || refusal.Code != dispatch.WriteIDTaken {
						return fmt.Errorf("convert the old owner stop of %s to backlog: %w", stop.issue, err)
					}
				}
			}
		}
		if _, err := w.pool.Exec(ctx, `delete from stopped_task_backlogs where issue = $1 and generation = $2`, stop.issue, stop.generation); err != nil {
			return err
		}
	}
	return nil
}
