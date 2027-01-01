package core

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type StreamOrigins struct {
	server     *Server
	viewer     model.Viewer
	unread     error
	seen       map[string]bool
	unanswered bool
}

func (s *Server) StreamOriginsFor(ctx context.Context, w http.ResponseWriter) *StreamOrigins {
	layer := blockPasserWithin(w)
	if layer == nil {
		return nil
	}
	viewer, unread := s.RequestViewer(ctx)
	if access.SeesEveryRow(viewer) {
		return nil
	}
	layer.PassBlocks()
	return &StreamOrigins{server: s, viewer: viewer, unread: unread, seen: map[string]bool{}}
}

type blockPasser interface{ PassBlocks() }

func blockPasserWithin(w http.ResponseWriter) blockPasser {
	for {
		if layer, found := w.(blockPasser); found {
			return layer
		}
		wrapper, wraps := w.(interface{ Unwrap() http.ResponseWriter })
		if !wraps {
			return nil
		}
		w = wrapper.Unwrap()
	}
}

// Hide takes the origins of agents that the reader does not see out of a block before it is written:
// texts are its parts that are JSON already, and actors are those that its values hold, each of which
// can be nil. It changes the actors themselves, so nobody else may read them.
func (origins *StreamOrigins) Hide(ctx context.Context, tx pgx.Tx, texts []*[]byte, actors ...*model.Actor) error {
	named := make([]contracts.DispatchAgents, len(texts))
	var placed []contracts.DispatchWorkflowActor
	for index, text := range texts {
		agents, err := contracts.FindDispatchAgents(*text)
		if err != nil {
			return err
		}
		named[index] = agents
		placed = append(placed, agents.Placed()...)
	}
	for _, actor := range actors {
		if agent, found := placedAgent(actor); found {
			placed = append(placed, agent)
		}
	}
	if len(placed) == 0 {
		return nil
	}
	if err := origins.ask(ctx, tx, placed); err != nil {
		return err
	}
	hides := AgentsHiddenFrom(origins.viewer, origins.seen)
	for index, text := range texts {
		*text = named[index].HideOrigins(hides)
	}
	for _, actor := range actors {
		if agent, found := placedAgent(actor); found && hides(agent) {
			actor.Origin, actor.Project = nil, nil
		}
	}
	return nil
}

func placedAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	if actor == nil || actor.Origin == nil && actor.Project == nil {
		return contracts.DispatchWorkflowActor{}, false
	}
	return workflowActorOf(actor).NamedAgent()
}

func (origins *StreamOrigins) ask(ctx context.Context, tx pgx.Tx, agents []contracts.DispatchWorkflowActor) error {
	if origins.unanswered {
		return nil
	}
	asked := slices.DeleteFunc(AgentsToAskFor(origins.viewer, agents), func(id string) bool {
		_, known := origins.seen[id]
		return known
	})
	var seen map[string]bool
	var unasked error
	if len(asked) > 0 {
		unasked = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) (err error) {
			seen, err = origins.server.ProjectVisibleSessions(ctx, savepoint, asked, origins.viewer)
			return err
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, id := range asked {
		origins.seen[id] = unasked == nil && seen[id]
	}
	if err := errors.Join(origins.unread, unasked); err != nil {
		origins.server.Log().WarnContext(ctx, "dispatch: a block of a list leaves without the origins of agents, since it could not be read which of them its caller sees",
			append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		origins.unread, origins.unanswered = nil, unasked != nil
	}
	return nil
}
