package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversation"
)

func (s *server) bindInboxCounts() {
	s.inboxCounts = conversation.NewInboxCounts(conversation.InboxCountsDeps{
		Store:                     s.deps.Store,
		ActingPerson:              s.actingPerson,
		RequestCredentialArgument: s.requestCredentialArgument,
		RequireProject: func(ctx context.Context, key string) error {
			_, err := s.loadProject(ctx, s.deps.Store.Pool, key)
			return err
		},
		Now:               func() time.Time { return s.clock().Now() },
		WriteHandlerError: s.writeHandlerError,
		WriteJSON:         WriteJSON,
	})
}

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(conversation.WaitingCountRoute(s.inboxCounts.WaitingCount))
	row.Refusals = []apicode.Refusal{undeclaredKeyRefusal}
	return row
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(conversation.ProjectWaitingCountRoute(s.inboxCounts.ProjectWaitingCount))
	row.Refusals = []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal}
	return row
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(conversation.SessionCountsRoute(s.inboxCounts.SessionCounts))
	row.Refusals = []apicode.Refusal{undeclaredKeyRefusal}
	return row
})
