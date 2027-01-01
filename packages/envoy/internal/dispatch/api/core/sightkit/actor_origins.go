package sightkit

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
	if NamesHiddenDaemon(viewer, id) {
		return "system", contracts.DispatchHiddenWorkflowActorID
	}
	return kind, id
}

func NamesHiddenDaemon(viewer model.Viewer, id string) bool {
	project, daemon := strings.CutPrefix(id, LegionDaemonSessionPrefix)
	return daemon && !NamesDaemonTo(viewer)(project)
}

// NobodysID is an id that no entry has: a writer's id past graphstore.MaxAddressBytes is refused.
var NobodysID = strings.Repeat("-", graphstore.MaxAddressBytes+1)

// AuthorAsked is the id that a list for viewer filters by where the request names author: NobodysID where the answer would
// not name that author to viewer.
func AuthorAsked(viewer model.Viewer, author string) string {
	if !access.SeesEveryRow(viewer) && NamesHiddenDaemon(viewer, author) {
		return NobodysID
	}
	return author
}

func isCaller(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return agent.ID != "" && agent.ID == viewer.Session
}

func namesHiddenProject(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return slices.ContainsFunc(agent.Projects(), func(project string) bool { return !viewer.Reads(project) })
}
