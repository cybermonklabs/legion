package core

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
)

// LeaveOutUnseenReplies takes the unread replies of each session whose conversation the request's
// viewer does not read out of a person's agent states. For the person at their own sign-in, their own
// marks on the session stay, and a session with no mark of theirs goes. For any other caller, an agent
// of theirs among them, the session goes with its marks.
func (s *Server) LeaveOutUnseenReplies(ctx context.Context, states UserAgentStates) (UserAgentStates, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) || len(states) == 0 {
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
	own := CallerAtOwnSignIn(ctx)
	for _, session := range unseen {
		state := states[session]
		state.UnreadReplies = 0
		if !own || state == (UserAgentState{}) {
			delete(states, session)
			continue
		}
		states[session] = state
	}
	return states, nil
}

// CallerAtOwnSignIn is access.AtOwnSignIn of the request's caller, and false for a request that carries none.
func CallerAtOwnSignIn(ctx context.Context) bool {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	return carried && access.AtOwnSignIn(lazy.Caller)
}
