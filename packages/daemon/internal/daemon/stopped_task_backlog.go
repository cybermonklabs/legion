package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Convert the old owner's instruction before the boot listing can admit the issue. The
// Dispatch move uses its own write identity, so retrying a boot cannot undo a later todo.
func (w *workflowRuntime) backlogLegacyOwnerStops(ctx context.Context) error {
	type stopped struct {
		issue, writeID string
		generation     int64
		observedSeq    int64
		current        bool
	}
	pending, err := store.ReadOnly(ctx, w.pool, "list legacy owner stops", func(ctx context.Context, tx pgx.Tx) ([]stopped, error) {
		rows, err := tx.Query(ctx, `select b.issue, b.write_id::text, b.generation, b.observed_seq, b.generation = i.generation
			from stopped_task_backlogs b join issues i on i.key = b.issue
			where i.project = $1 order by b.issue`, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (stopped, error) {
			var stop stopped
			err := row.Scan(&stop.issue, &stop.writeID, &stop.generation, &stop.observedSeq, &stop.current)
			return stop, err
		})
	})
	if err != nil {
		return err
	}
	for _, stop := range pending {
		if stop.current {
			if err := w.convertLegacyOwnerStop(ctx, stop.issue, stop.observedSeq, stop.writeID); err != nil {
				return err
			}
		}
		if _, err := w.pool.Exec(ctx, `delete from stopped_task_backlogs where issue = $1 and generation = $2`, stop.issue, stop.generation); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) convertLegacyOwnerStop(ctx context.Context, key string, observedSeq int64, writeID string) error {
	for {
		issue, err := w.dispatch.IssueRow(ctx, key)
		if dispatch.Missing(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s before converting its old owner stop: %w", key, err)
		}
		if record.OutOfWorkflow(issue.Status) {
			return nil
		}
		if issue.LastSeq > observedSeq {
			events, err := w.dispatch.EventsAfter(ctx, key, observedSeq)
			if err != nil {
				return err
			}
			change, err := intake.FirstStatusChange(events, false)
			if err != nil || change != nil {
				return err
			}
		}
		_, err = w.dispatch.SetStatusMarked(ctx, issue, "backlog", writeID, 0)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) {
			switch refusal.Code {
			case dispatch.WriteIDTaken:
				return nil
			case "ISSUE_CHANGED":
				// Read the newer events before trying the write. A person's newer move prevails.
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("convert the old owner stop of %s to backlog: %w", key, err)
		}
		return nil
	}
}
