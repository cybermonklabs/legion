package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) SeenSessionTitles(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
	if viewer, held := ViewerFrom(ctx); held {
		seen, err := s.ProjectVisibleSessions(ctx, q, ids, viewer)
		if err != nil {
			return nil, err
		}
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !seen[id] })
	}
	return delivery.ResolveSessionTitles(ctx, q, ids)
}

// HiddenAgents tells which of agents viewer does not see: each that names a project hidden from
// viewer, and by one question for all the others each that the list of agents hides, since an agent
// can work in more projects than the one it names. Where the question fails, it hides all that it
// asked for and answers the failure too.
func (s *Server) HiddenAgents(ctx context.Context, viewer model.Viewer, agents []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), AgentsToAskFor(viewer, agents), viewer)
	return AgentsHiddenFrom(viewer, seen), err
}

func (s *Server) WarnOriginsUnread(ctx context.Context, err error) {
	s.Log().WarnContext(ctx, "dispatch: the origins of agents are left out, since it could not be read which of them the reader sees",
		append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}
