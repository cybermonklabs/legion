package conversationkit

import (
	"context"

	"maps"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func (s *Server) withUnsubscribeRequests(ctx context.Context, own core.Owner, subscribers []Subscriber, subjects ...EventSubject) ([]Subscriber, error) {
	column, value, err := core.SubscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	requests, err := core.UnsubscribeRequests(ctx, pool, column, value)
	if err != nil {
		return nil, err
	}
	requested := make(map[string]Subscriber)
	for _, request := range requests {
		if !request.Open {
			continue
		}
		topics := exactTopics(request.Topics, subjects...)
		if len(topics) == 0 {
			continue
		}
		requested[request.SessionID] = Subscriber{
			SessionID: request.SessionID, Topics: mergedTopics(requested[request.SessionID].Topics, topics),
			Removable: true, UnsubscribeRequested: true,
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
