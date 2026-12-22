package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// legacyStopRefusedKind is the kind of the operator's alert that Dispatch refused the conversion
// of an earlier release's owner stop (tellLegacyStopRefused).
const legacyStopRefusedKind = "legacy-stop-refused"

// Convert the old owner's instruction before the boot listing can admit the issue. The
// Dispatch move uses its own write identity, so retrying a boot cannot undo a later todo.
//
// Each queue row ends one of three ways. A taken, superseded or unowed conversion deletes it. A
// conversion Dispatch refuses for good (refusedForGood) records the refusal on the row, tells the
// operator once through the alert route and lets the boot go on, so the task runs again from its
// place: the conversion is tried at this one boot, before any launch, and never later, when
// its stop would land on work that has run since. A refusal the alert route could not publish
// is told again at the next boot; a told row stays as the record of the refusal. Every other
// failure, a Dispatch that does not answer among them, fails the boot, which tries the
// conversion again before any launch.
func (w *workflowRuntime) backlogLegacyOwnerStops(ctx context.Context) error {
	type stopped struct {
		issue, writeID       string
		generation           int64
		observedSeq          int64
		stoppedNoEarlierThan time.Time
		current, refused     bool
		refusal              string
	}
	pending, err := store.ReadOnly(ctx, w.pool, "list legacy owner stops", func(ctx context.Context, tx pgx.Tx) ([]stopped, error) {
		rows, err := tx.Query(ctx, `select b.issue, b.write_id::text, b.generation, b.observed_seq,
			b.stopped_no_earlier_than, b.generation = i.generation, b.refused_at is not null, coalesce(b.refusal, '')
			from stopped_task_backlogs b join issues i on i.key = b.issue
			where i.project = $1 and b.told_at is null order by b.issue`, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (stopped, error) {
			var stop stopped
			err := row.Scan(&stop.issue, &stop.writeID, &stop.generation, &stop.observedSeq, &stop.stoppedNoEarlierThan, &stop.current,
				&stop.refused, &stop.refusal)
			return stop, err
		})
	})
	if err != nil {
		return err
	}
	for _, stop := range pending {
		if stop.refused {
			if err := w.tellLegacyStopRefused(ctx, stop.issue, stop.generation, stop.refusal); err != nil {
				return err
			}
			continue
		}
		if stop.current {
			refusal, err := w.convertLegacyOwnerStop(ctx, stop.issue, stop.observedSeq, stop.stoppedNoEarlierThan, stop.writeID)
			if err != nil {
				return err
			}
			if refusal != nil {
				if _, err := w.pool.Exec(ctx, `update stopped_task_backlogs set refused_at = now(), refusal = $3
					where issue = $1 and generation = $2`, stop.issue, stop.generation, refusal.Error()); err != nil {
					return err
				}
				if err := w.tellLegacyStopRefused(ctx, stop.issue, stop.generation, refusal.Error()); err != nil {
					return err
				}
				continue
			}
		}
		if _, err := w.pool.Exec(ctx, `delete from stopped_task_backlogs where issue = $1 and generation = $2`, stop.issue, stop.generation); err != nil {
			return err
		}
	}
	return nil
}

// convertLegacyOwnerStop moves key to backlog through Dispatch for its old owner stop, or finds
// the move no longer owed. It answers Dispatch's refusal where Dispatch refused the move for good
// (refusedForGood), and an error for every other failure.
func (w *workflowRuntime) convertLegacyOwnerStop(ctx context.Context, key string, observedSeq int64, stoppedNoEarlierThan time.Time, writeID string) (*dispatch.Error, error) {
	for {
		issue, err := w.dispatch.IssueRow(ctx, key)
		if dispatch.Missing(err) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s before converting its old owner stop: %w", key, err)
		}
		if record.OutOfWorkflow(issue.Status) {
			return nil, w.recordLegacyBacklog(ctx, issue)
		}
		// The daemon could have seen a later move while it still recorded a stopped task.
		// Dispatch's sequence at migration is not the sequence at the historical stop.
		events, err := w.dispatch.EventsAfter(ctx, key, 0)
		if err != nil {
			return nil, err
		}
		for _, event := range events {
			change, err := intake.StatusChangeOf(event)
			if err != nil {
				return nil, err
			}
			if change.Seq > issue.LastSeq {
				break
			}
			if change.Changed && !change.DaemonActor &&
				(change.At.After(stoppedNoEarlierThan) || change.At.IsZero() && change.Seq > observedSeq) {
				return nil, nil
			}
		}
		written, err := w.dispatch.SetStatusMarked(ctx, issue, "backlog", writeID, 0)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) {
			switch refusal.Code {
			case dispatch.WriteIDTaken:
				return nil, nil
			case "ISSUE_CHANGED":
				// Read the newer events before trying the write. A person's newer move prevails.
				continue
			}
		}
		if refused, forGood := refusedForGood(err); forGood {
			return refused, nil
		}
		if err != nil {
			return nil, fmt.Errorf("convert the old owner stop of %s to backlog: %w", key, err)
		}
		return nil, w.recordLegacyBacklog(ctx, written)
	}
}

// refusedForGood is Dispatch's refusal of a conversion's write that a later boot would meet
// again, and whether err is one: a refusal Dispatch makes the same way however often the write is
// made (dispatch.PermanentRefusal), or a 403 carrying one of Dispatch's codes, its judgement that
// this writer may not make this move (STATUS_WRITE_NOT_PERMITTED and LEGION_LABEL_NOT_PERMITTED
// among them). Dispatch.PermanentRefusal leaves a 403 to the caller, since a credential an operator
// restores may be taken later; the conversion is owed only before the task runs again, so for it
// such a refusal is final too.
func refusedForGood(err error) (*dispatch.Error, bool) {
	if refusal, permanent := dispatch.PermanentRefusal(err); permanent {
		return refusal, true
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusForbidden && refusal.Code != "" {
		return refusal, true
	}
	return nil, false
}

// tellLegacyStopRefused tells the operator, through the alert route, that Dispatch refused the
// conversion of key's old owner stop, and records on the queue row that it was told, so a later
// boot tells nothing again. A route with no alert topic writes the alert to the log alone
// (alertline.ErrNoTopic), and that is the whole of the telling. A publish that fails is logged and
// left untold: the next boot tells it again, and this boot goes on.
func (w *workflowRuntime) tellLegacyStopRefused(ctx context.Context, key string, generation int64, refusal string) error {
	alert := alertline.Alert{Project: w.dispatchProject, Kind: legacyStopRefusedKind, Issue: key,
		Key:  fmt.Sprintf("legacy-stop/%s/%d", key, generation),
		Text: fmt.Sprintf("Dispatch refused to move %s to backlog for the stop its owner gave under an earlier release: %s. The boot went on without that stop, so the work of %s runs again from its place. Move %s to backlog as a person or as the project's controller if it must stay stopped.", key, refusal, key, key)}
	if err := w.alerts.Deliver(ctx, alert); err != nil && !errors.Is(err, alertline.ErrNoTopic) {
		w.log.Error("the alert of a refused conversion of an old owner stop was not published; the next boot sends it again",
			"issue", key, "error", err)
		return nil
	}
	_, err := w.pool.Exec(ctx, `update stopped_task_backlogs set told_at = now() where issue = $1 and generation = $2`, key, generation)
	return err
}

func (w *workflowRuntime) recordLegacyBacklog(ctx context.Context, issue dispatch.Issue) error {
	if issue.Status != "backlog" {
		return nil
	}
	fact := intake.ListedIssue(summaryOf(issue))
	_, err := intake.ApplyFact(ctx, w.pool, "boot-legacy-backlog", fmt.Sprintf("%s/backlog/%d", issue.Key, issue.LastSeq), fact, w.handlers...)
	return err
}
