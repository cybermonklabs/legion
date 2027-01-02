package core

import (
	"context"

	"fmt"

	"time"

	"github.com/jackc/pgx/v5"
)

type RecordedUnsubscribeRequest struct {
	ID          int64
	SessionID   string
	Topics      []string
	RequestedAt time.Time
	Open        bool
}

func UnsubscribeRequests(ctx context.Context, q Queryer, column string, value any) ([]RecordedUnsubscribeRequest, error) {
	return unsubscribeRequests(ctx, q, column, value, nil)
}

// SessionUnsubscribeRequests reads an owner's requests and reports for one session.
func SessionUnsubscribeRequests(ctx context.Context, q Queryer, own Owner, sessionID string) ([]RecordedUnsubscribeRequest, error) {
	column, value, err := SubscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	return unsubscribeRequests(ctx, q, column, value, &sessionID)
}

func unsubscribeRequests(ctx context.Context, q Queryer, column string, value any, sessionID *string) ([]RecordedUnsubscribeRequest, error) {
	scope, args := "", []any{value}
	if sessionID != nil {
		scope, args = ` and payload ->> 'session_id' = $2`, append(args, *sessionID)
	}
	rows, err := q.Query(ctx, `
		with subscription as (
			select id, type, payload, created_at,
				type = 'subscription.removed'
					and payload -> 'reported' is not distinct from 'true'::jsonb as is_report,
				type = 'subscription.remove_requested'
					and payload -> 'pending' is not distinct from 'true'::jsonb as half_done
			from events
			where `+column+` = $1`+scope+`
			  and type in ('subscription.removed', 'subscription.remove_requested')
		)
		select request.id, request.payload ->> 'session_id', request.payload -> 'topics', request.created_at,
			not exists (
				select 1 from subscription answer
				where answer.type = 'subscription.removed'
				  and answer.payload ->> 'request_event_id' = request.id::text
				  and (answer.is_report or request.half_done)
			)
		from subscription request
		where not request.is_report
		order by request.created_at, request.id
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe requests: %w", err)
	}
	requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RecordedUnsubscribeRequest, error) {
		var request RecordedUnsubscribeRequest
		err := row.Scan(&request.ID, &request.SessionID, &request.Topics, &request.RequestedAt, &request.Open)
		return request, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe requests: %w", err)
	}
	return requests, nil
}
