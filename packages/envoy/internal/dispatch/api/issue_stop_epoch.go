package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func isWorkStopStatus(status string) bool {
	switch status {
	case "backlog", "icebox", "triage", "done":
		return true
	default:
		return false
	}
}

const workStopEpochSQL = "run_epoch = run_epoch + 1"

func openDescendantProjects(ctx context.Context, tx pgx.Tx, descendants []refs.IssueDescendant) ([]string, error) {
	if len(descendants) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(descendants))
	for _, child := range descendants {
		keys = append(keys, child.Key)
	}
	rows, err := tx.Query(ctx, `select distinct project_key from issues where key = any($1) and closed_at is null`, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *server) stopWorkDescendants(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer issueWriter, controller bool, root string, rootRunEpoch int64, descendants []refs.IssueDescendant) ([]*model.Event, error) {
	var appended []*model.Event
	for _, child := range descendants {
		key := child.Key
		before, err := s.loadIssue(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if before.ClosedAt != nil {
			continue
		}
		after := before
		if err := tx.QueryRow(ctx, `update issues set status = 'backlog', `+workStopEpochSQL+`,
			updated_at = `+issueUpdatedNow+` where key = $1 returning status, run_epoch, updated_at`, key).
			Scan(&after.Status, &after.RunEpoch, &after.UpdatedAt); err != nil {
			return nil, err
		}
		changed := issueChangedFields(before, after)
		payload, err := buildIssueWriteEventPayload(ctx, tx, before, after, changed)
		if err != nil {
			return nil, err
		}
		payload.StoppedByIssue = root
		payload.StoppedByIssueRunEpoch = rootRunEpoch
		updated, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", writer.actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, updated)
		if err := queueIssueEngineEvents(ledger, writer, controller, before, after, changed, "", nil, &root); err != nil {
			return nil, err
		}
	}
	return appended, nil
}
