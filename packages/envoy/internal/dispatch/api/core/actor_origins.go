package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionHidden tells which of ids the caller of ctx does not see. A caller sees itself, and one whose request
// holds no viewer sees each.
func (s *Server) SessionHidden(ctx context.Context, q store.Queryer, ids []string) (func(id string) bool, error) {
	viewer, held := ViewerFrom(ctx)
	if !held {
		return func(string) bool { return false }, nil
	}
	seen, err := s.ProjectVisibleSessions(ctx, q, ids, viewer)
	if err != nil {
		return nil, err
	}
	return func(id string) bool { return !seen[id] && (id == "" || id != viewer.Session) }, nil
}

// LeaveOutHiddenFollowers takes out of each list the sessions that the caller of ctx does not see, as SessionHidden
// tells. It is for an answer alone: who gets a reply does not go by who reads the list.
func (s *Server) LeaveOutHiddenFollowers(ctx context.Context, q Queryer, lists ...*[]model.AskFollower) error {
	var sessions []string
	for _, list := range lists {
		for _, follower := range *list {
			sessions = append(sessions, follower.SessionID)
		}
	}
	slices.Sort(sessions)
	hidden, err := s.SessionHidden(ctx, q, slices.Compact(sessions))
	if err != nil {
		return fmt.Errorf("read which followers the caller sees: %w", err)
	}
	for _, list := range lists {
		*list = slices.DeleteFunc(*list, func(follower model.AskFollower) bool { return hidden(follower.SessionID) })
	}
	return nil
}

func (s *Server) SeenSessionTitles(ctx context.Context, q store.Queryer, ids []string) (map[string]string, error) {
	hidden, err := s.SessionHidden(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	return delivery.ResolveSessionTitles(ctx, q, slices.DeleteFunc(slices.Clone(ids), hidden))
}

// HiddenAgents tells which of agents viewer does not see: each that names a project hidden from
// viewer, and by one question for all the others each that viewer does not see (ProjectVisibleSessions),
// since an agent can work in more projects than the one it names. Where the question fails, it hides all that it
// asked for and answers the failure too.
func (s *Server) HiddenAgents(ctx context.Context, viewer model.Viewer, agents []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), AgentsToAskFor(viewer, agents), viewer)
	return AgentsHiddenFrom(viewer, seen), err
}

func (s *Server) WarnOriginsUnread(ctx context.Context, err error) {
	s.Log().WarnContext(ctx, "dispatch: the origins of agents are left out, since it could not be read which of them the reader sees",
		append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}
