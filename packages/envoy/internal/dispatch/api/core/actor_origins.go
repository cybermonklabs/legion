package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AgentsToAskFor(viewer model.Viewer, agents []contracts.DispatchWorkflowActor) []string {
	var asked []string
	for _, agent := range agents {
		if agent.ID != "" && !isCaller(viewer, agent) && !namesHiddenProject(viewer, agent) {
			asked = append(asked, agent.ID)
		}
	}
	slices.Sort(asked)
	return slices.Compact(asked)
}

func AgentsHiddenFrom(viewer model.Viewer, seen map[string]bool) func(contracts.DispatchWorkflowActor) bool {
	return func(agent contracts.DispatchWorkflowActor) bool {
		return !isCaller(viewer, agent) && (namesHiddenProject(viewer, agent) || !seen[agent.ID])
	}
}

func isCaller(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return agent.ID != "" && agent.ID == viewer.Session
}

func namesHiddenProject(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return slices.ContainsFunc(agent.Projects(), func(project string) bool { return !viewer.Reads(project) })
}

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
