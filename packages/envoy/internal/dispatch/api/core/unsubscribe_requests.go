package core

import (
	"context"

	"fmt"
	"maps"

	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

type RecordedUnsubscribeRequest struct {
	ID          int64
	SessionID   string
	Topics      []string
	RequestedAt time.Time
	Open        bool
}

// UnsubscribeSight is a CTE that resolves the credential argument (access.CredentialArgument) that
// parameter binds in the statement's own snapshot, so access that ends before the read hides the
// row, and the clause that passes an event of an issue or document that credential sees.
func UnsubscribeSight(parameter string) (cte, clause string) {
	return `unsubscribe_viewer as materialized (select ` + access.ResolveArgumentSQL(parameter) + ` as arg)`,
		access.ItemOwnerClause("issue_key", "artifact_id", `(select arg from unsubscribe_viewer)`)
}

// UnsubscribeRequests reads the unsubscribe requests whose column equals value, oldest first. With
// credential, a credential argument, it reads only those of the issues and documents it sees.
func UnsubscribeRequests(ctx context.Context, q Queryer, column string, value any, credential ...[]byte) ([]RecordedUnsubscribeRequest, error) {
	viewer, seen, args := "", "", []any{value}
	if len(credential) > 0 {
		cte, clause := UnsubscribeSight("$2")
		viewer, seen, args = cte+`, `, ` and `+clause, append(args, credential[0])
	}
	rows, err := q.Query(ctx, `
		with `+viewer+`subscription as (
			select id, type, payload, created_at,
				type = 'subscription.removed'
					and payload -> 'reported' is not distinct from 'true'::jsonb as is_report,
				type = 'subscription.remove_requested'
					and payload -> 'pending' is not distinct from 'true'::jsonb as half_done
			from events
			where `+column+` = $1
			  and type in ('subscription.removed', 'subscription.remove_requested')`+seen+`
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

func (s *Server) withUnsubscribeRequests(ctx context.Context, own Owner, subscribers []Subscriber) ([]Subscriber, error) {
	column, value, err := SubscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	requests, err := UnsubscribeRequests(ctx, pool, column, value)
	if err != nil {
		return nil, err
	}
	requested := make(map[string]Subscriber)
	for _, request := range requests {
		if request.Open {
			requested[request.SessionID] = Subscriber{
				SessionID: request.SessionID, Topics: mergedTopics(requested[request.SessionID].Topics, request.Topics),
				Removable: true, UnsubscribeRequested: true, requestedAt: request.RequestedAt.UnixMilli(),
			}
		}
	}
	for index := range subscribers {
		row := &subscribers[index]
		if request, open := requested[row.SessionID]; open {
			row.UnsubscribeRequested, row.Removable, row.requestedAt = true, true, request.requestedAt
			delete(requested, row.SessionID)
		}
	}
	unlisted := slices.Sorted(maps.Keys(requested))
	registered, err := s.Deps.Envoy.SessionsByID(ctx, unlisted)
	if err != nil {
		return nil, err
	}
	added := make(map[string]envoy.Session, len(unlisted))
	for _, session := range registered {
		added[session.SessionID] = session
	}
	unregistered := slices.DeleteFunc(unlisted, func(sessionID string) bool {
		_, found := added[sessionID]
		return found
	})
	known, err := s.ResolveBroadcastSessions(ctx, unregistered)
	if err != nil {
		return nil, err
	}
	maps.Copy(added, known)
	for sessionID, session := range added {
		row := requested[sessionID]
		row.describe(session)
		subscribers = append(subscribers, row)
	}
	return subscribers, nil
}
