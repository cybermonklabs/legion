package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func isWorkStopStatus(status string) bool {
	switch status {
	case "backlog", "icebox", "triage", "done":
		return true
	default:
		return false
	}
}

// The caller holds the dependency lock, then takes the owners this walk returns in the
// same order as a parent change, before the root or any child emits an event.
func openWorkDescendants(ctx context.Context, tx pgx.Tx, root string) ([]string, error) {
	rows, err := tx.Query(ctx, `with recursive tree(key, closed_at) as (
		select key, closed_at from issues where parent_key = $1
		union all
		select i.key, i.closed_at from issues i join tree p on i.parent_key = p.key
	)
	select key from tree where closed_at is null order by key`, root)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *server) stopWorkDescendants(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer issueWriter, root string, descendants []string) ([]*model.Event, error) {
	var appended []*model.Event
	for _, key := range descendants {
		before, err := s.loadIssue(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if before.ClosedAt != nil {
			continue
		}
		after := before
		if err := tx.QueryRow(ctx, `update issues set status = 'backlog', run_epoch = run_epoch + 1,
			updated_at = `+issueUpdatedNow+` where key = $1 returning status, run_epoch, updated_at`, key).
			Scan(&after.Status, &after.RunEpoch, &after.UpdatedAt); err != nil {
			return nil, err
		}
		if before.Claim != nil {
			if err := writeIssueClaim(ctx, tx, key, nil); err != nil {
				return nil, err
			}
			after.Claim = nil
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
		fact, err := s.queueIssueEngineEvents(ledger, writer, before, after, changed, "", &root)
		if err != nil {
			return nil, err
		}
		appended = append(appended, fact...)
		if before.Claim != nil {
			released, err := s.queueEvent(ledger, claimEvent("issue.released", key, writer.actor, after, before.Claim, "stop_by_parent", payload.Ancestors))
			if err != nil {
				return nil, err
			}
			appended = append(appended, released)
		}
	}
	return appended, nil
}
