package core

import (
	"context"

	"fmt"

	"time"

	"github.com/jackc/pgx/v5"
)

type RecordedUnsubscribeRequest struct {
	ID          int64
	Owner       Owner
	SessionID   string
	Topics      []string
	RequestedAt time.Time
	Open        bool
}

func UnsubscribeRequests(ctx context.Context, q Queryer, column string, value any) ([]RecordedUnsubscribeRequest, error) {
	return unsubscribeRequests(ctx, q, column+" = $1", value)
}

func AgentUnsubscribeRequests(ctx context.Context, q Queryer, agent string) ([]RecordedUnsubscribeRequest, error) {
	return unsubscribeRequests(ctx, q, "id = any(array(select found.id from public.dispatch_subscription_event_keys(array[$1::text]) found))", agent)
}

func unsubscribeRequests(ctx context.Context, q Queryer, which string, value any) ([]RecordedUnsubscribeRequest, error) {
	rows, err := q.Query(ctx, `
		with subscription as (
			select id, issue_key, artifact_id, type, payload, created_at,
				type = 'subscription.removed'
					and payload -> 'reported' is not distinct from 'true'::jsonb as is_report,
				type = 'subscription.remove_requested'
					and payload -> 'pending' is not distinct from 'true'::jsonb as half_done
			from events
			where `+which+`
			  and type in ('subscription.removed', 'subscription.remove_requested')
		)
		select request.id, request.issue_key, request.artifact_id::text, request.payload ->> 'session_id', request.payload -> 'topics', request.created_at,
			not exists (
				select 1 from subscription answer
				where answer.type = 'subscription.removed'
				  and answer.payload ->> 'request_event_id' = request.id::text
				  and (answer.is_report or request.half_done)
			)
		from subscription request
		where not request.is_report
		order by request.created_at, request.id
	`, value)
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe requests: %w", err)
	}
	requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RecordedUnsubscribeRequest, error) {
		var request RecordedUnsubscribeRequest
		err := row.Scan(&request.ID, &request.Owner.IssueKey, &request.Owner.ArtifactID, &request.SessionID, &request.Topics, &request.RequestedAt, &request.Open)
		return request, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe requests: %w", err)
	}
	return requests, nil
}
