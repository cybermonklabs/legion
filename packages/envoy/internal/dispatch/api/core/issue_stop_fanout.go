package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const stopFanoutOpenSQL = `i.closed_at is null and i.status <> 'done'`

var stopFanoutWalkStatement = `
	with recursive reached as (
		select i.key, i.is_open, 1 as depth, array[$1::text, i.key] as path
		from (select i.key, (` + stopFanoutOpenSQL + `) as is_open
		      from issues i where i.parent_key = $1 and i.key <> $1) i
		union all
		select i.key, i.is_open, r.depth + 1, r.path || i.key
		from reached r
		join lateral (
			select i.key, (` + stopFanoutOpenSQL + `) as is_open from issues i where i.parent_key = r.key
			offset 0
		) i on true
		where r.depth < ` + ParentDepthCapSQL + ` and not (i.key = any(r.path))
	)
	select key from reached where is_open order by key`

func stopCauseOf(before, after model.Issue, cancelled bool) (string, bool) {
	switch {
	case cancelled && before.Status != after.Status && after.Status == "done":
		return contracts.DispatchStopCauseCancelled, true
	case before.Status != after.Status && isBacklogStatus(after.Status) && !isBacklogStatus(before.Status):
		return contracts.DispatchStopCauseBacklog, true
	case carriesLegion(before.Labels) && !carriesLegion(after.Labels):
		return contracts.DispatchStopCauseLabelRemoved, true
	}
	return "", false
}

func isBacklogStatus(status string) bool {
	return status == "backlog" || status == "icebox" || status == "triage"
}

// StopFanoutRecipients reads the open descendants a stop of key reaches, in the same order before
// and after locking, so the patch can compare the lists directly.
func StopFanoutRecipients(ctx context.Context, q store.Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, stopFanoutWalkStatement, key)
	if err != nil {
		return nil, fmt.Errorf("walk the open descendants of %s: %w", key, err)
	}
	recipients, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("walk the open descendants of %s: %w", key, err)
	}
	return recipients, nil
}

func (s *Server) queueDescendantStops(
	ledger *docs.Ledger, actor model.Actor, stopped, cause string, recipients []string,
) ([]*model.Event, error) {
	if !contracts.IsDispatchStopCause(cause) {
		return nil, fmt.Errorf("queue the stop of %s: unknown cause %q", stopped, cause)
	}
	queued := make([]*model.Event, 0, len(recipients))
	for _, recipient := range recipients {
		event, err := s.QueueEvent(ledger, model.IssueStopped.New(
			IssueOwner(recipient).Event(actor), actor, model.IssueStoppedEventPayload{By: stopped, Cause: cause},
		))
		if err != nil {
			return nil, fmt.Errorf("queue the stop of %s on %s: %w", stopped, recipient, err)
		}
		queued = append(queued, event)
	}
	return queued, nil
}
