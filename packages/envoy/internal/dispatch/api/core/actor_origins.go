package core

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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

// NamesDaemonTo says of which projects viewer may read the Legion daemon's id, which holds the project's key: of those that
// it reads, and a daemon its own.
func NamesDaemonTo(viewer model.Viewer) func(project string) bool {
	return func(project string) bool {
		return viewer.Reads(project) || viewer.Session == LegionDaemonSessionPrefix+project
	}
}

// ActorToldTo is the kind and the id of an actor in a sentence for viewer, in which the Legion daemon of a project that viewer
// does not see is the system actor `dispatch`.
func ActorToldTo(viewer model.Viewer, kind, id string) (string, string) {
	if namesHiddenDaemon(viewer, id) {
		return "system", contracts.DispatchHiddenWorkflowActorID
	}
	return kind, id
}

func namesHiddenDaemon(viewer model.Viewer, id string) bool {
	project, daemon := strings.CutPrefix(id, LegionDaemonSessionPrefix)
	return daemon && !NamesDaemonTo(viewer)(project)
}

func isCaller(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return agent.ID != "" && agent.ID == viewer.Session
}

func namesHiddenProject(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return slices.ContainsFunc(agent.Projects(), func(project string) bool { return !viewer.Reads(project) })
}

// SessionHidden tells which of ids the caller of ctx does not see. A caller sees itself, and one whose request
// holds no viewer sees each.
func (s *Server) SessionHidden(ctx context.Context, q Queryer, ids []string) (func(id string) bool, error) {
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

func (s *Server) SeenSessionTitles(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
	hidden, err := s.SessionHidden(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	return delivery.ResolveSessionTitles(ctx, q, slices.DeleteFunc(slices.Clone(ids), hidden))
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
