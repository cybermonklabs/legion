package conversationkit

import (
	"context"

	"maps"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func (s *Server) withUnsubscribeRequests(ctx context.Context, own core.Owner, subscribers []Subscriber) ([]Subscriber, error) {
	column, value, err := core.SubscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	requests, err := core.UnsubscribeRequests(ctx, s.StoreOf(ctx).Pool, column, value)
	if err != nil {
		return nil, err
	}
	requested := make(map[string]Subscriber)
	for _, request := range requests {
		if request.Open {
			requested[request.SessionID] = Subscriber{
				SessionID: request.SessionID, Topics: mergedTopics(requested[request.SessionID].Topics, request.Topics),
				Removable: true, UnsubscribeRequested: true,
			}
		}
	}
	for index := range subscribers {
		row := &subscribers[index]
		if _, open := requested[row.SessionID]; open {
			row.UnsubscribeRequested, row.Removable = true, true
			delete(requested, row.SessionID)
		}
	}
	unlisted := slices.Sorted(maps.Keys(requested))
	added, err := s.KnownSessions(ctx, unlisted)
	if err != nil {
		return nil, err
	}
	for sessionID, session := range added {
		row := requested[sessionID]
		row.describe(session)
		subscribers = append(subscribers, row)
	}
	return subscribers, nil
}

// KnownSessions reads what the Envoy listener or, for a session that it does not know, its last broadcast tells of the
// sessions of ids. It leaves out each session that neither knows.
func (s *Server) KnownSessions(ctx context.Context, ids []string) (map[string]envoy.Session, error) {
	registered, err := s.Deps.Envoy.SessionsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	known := make(map[string]envoy.Session, len(ids))
	for _, session := range registered {
		known[session.SessionID] = session
	}
	unregistered := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		_, found := known[id]
		return found
	})
	broadcast, err := s.ResolveBroadcastSessions(ctx, unregistered)
	if err != nil {
		return nil, err
	}
	maps.Copy(known, broadcast)
	return known, nil
}
