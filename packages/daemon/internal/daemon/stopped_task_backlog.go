package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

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
		issue, writeID       string
		generation           int64
		observedSeq          int64
		stoppedNoEarlierThan time.Time
		current              bool
	}
	pending, err := store.ReadOnly(ctx, w.pool, "list legacy owner stops", func(ctx context.Context, tx pgx.Tx) ([]stopped, error) {
		rows, err := tx.Query(ctx, `select b.issue, b.write_id::text, b.generation, b.observed_seq,
			b.stopped_no_earlier_than, b.generation = i.generation
			from stopped_task_backlogs b join issues i on i.key = b.issue
			where i.project = $1 order by b.issue`, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (stopped, error) {
			var stop stopped
			err := row.Scan(&stop.issue, &stop.writeID, &stop.generation, &stop.observedSeq, &stop.stoppedNoEarlierThan, &stop.current)
			return stop, err
		})
	})
	if err != nil {
		return err
	}
	for _, stop := range pending {
		if stop.current {
			converted, err := w.convertLegacyOwnerStop(ctx, stop.issue, stop.observedSeq, stop.stoppedNoEarlierThan, stop.writeID)
			if err != nil {
				return err
			}
			if !converted {
				continue
			}
		}
		if _, err := w.pool.Exec(ctx, `delete from stopped_task_backlogs where issue = $1 and generation = $2`, stop.issue, stop.generation); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) convertLegacyOwnerStop(ctx context.Context, key string, observedSeq int64, stoppedNoEarlierThan time.Time, writeID string) (bool, error) {
	for {
		issue, err := w.dispatch.IssueRow(ctx, key)
		if dispatch.Missing(err) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read %s before converting its old owner stop: %w", key, err)
		}
		if record.OutOfWorkflow(issue.Status) {
			return true, w.recordLegacyBacklog(ctx, issue)
		}
		// The daemon could have seen a later move while it still recorded a stopped task.
		// Dispatch's sequence at migration is not the sequence at the historical stop.
		events, err := w.dispatch.EventsAfter(ctx, key, 0)
		if err != nil {
			return false, err
		}
		for _, event := range events {
			change, err := intake.StatusChangeOf(event)
			if err != nil {
				return false, err
			}
			if change.Seq > issue.LastSeq {
				break
			}
			if change.Changed && !change.DaemonActor &&
				(change.At.After(stoppedNoEarlierThan) || change.At.IsZero() && change.Seq > observedSeq) {
				return true, nil
			}
		}
		written, err := w.dispatch.SetStatusMarked(ctx, issue, "backlog", writeID, 0)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) {
			switch refusal.Code {
			case dispatch.WriteIDTaken:
				return true, nil
			case "ISSUE_CHANGED":
				// Read the newer events before trying the write. A person's newer move prevails.
				continue
			case "LEGION_STOP_WRITER":
				w.log.Error("Dispatch refused a historical owner stop; move the issue to backlog as a person or project controller",
					"issue", key, "error", err)
				return false, nil
			}
		}
		if err != nil {
			return false, fmt.Errorf("convert the old owner stop of %s to backlog: %w", key, err)
		}
		return true, w.recordLegacyBacklog(ctx, written)
	}
}

func (w *workflowRuntime) recordLegacyBacklog(ctx context.Context, issue dispatch.Issue) error {
	if issue.Status != "backlog" {
		return nil
	}
	fact := intake.ListedIssue(summaryOf(issue))
	_, err := intake.ApplyFact(ctx, w.pool, "boot-legacy-backlog", fmt.Sprintf("%s/backlog/%d", issue.Key, issue.LastSeq), fact, w.handlers...)
	return err
}
