package core

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

// LeaveOutUnseenAgents takes each session whose conversation the request's viewer does not read out of a
// person's agent states, with its marks. The person at their own sign-in keeps their marks on each
// session, and its unread replies hold none that they may not read (UnreadDirectRepliesCTE).
func (s *Server) LeaveOutUnseenAgents(ctx context.Context, states UserAgentStates) (UserAgentStates, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) || CallerAtOwnSignIn(ctx) || len(states) == 0 {
		return states, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := s.Deps.Store.Pool.Query(ctx, `select session_id from unnest($1::text[]) session_id
		where not `+access.PartyClause("array['session:' || session_id]", "$2"),
		slices.Sorted(maps.Keys(states)), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which sessions the viewer does not read: %w", err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which sessions the viewer does not read: %w", err)
	}
	for _, session := range unseen {
		delete(states, session)
	}
	return states, nil
}

// CallerAtOwnSignIn is access.AtOwnSignIn of the request's caller, and false for a request that carries none.
func CallerAtOwnSignIn(ctx context.Context) bool {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	return carried && access.AtOwnSignIn(lazy.Caller)
}
