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

const workStopEpochSQL = "run_epoch = run_epoch + 1, architect_session_attempt = null"

func descendantsBelow(rows []refs.IssueDescendant, root, target string) []refs.IssueDescendant {
	if root == target {
		return rows
	}
	parents := map[string]bool{target: true}
	var descendants []refs.IssueDescendant
	for _, row := range rows {
		if parents[row.Parent] {
			parents[row.Key] = true
			descendants = append(descendants, row)
		}
	}
	return descendants
}

func (s *server) stopWorkDescendants(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer issueWriter, root string, descendants []refs.IssueDescendant) ([]*model.Event, error) {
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
		updated, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", writer.actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, updated)
		if err := queueIssueEngineEvents(ledger, writer, false, false, before, after, changed, "", nil, &root); err != nil {
			return nil, err
		}
	}
	return appended, nil
}
