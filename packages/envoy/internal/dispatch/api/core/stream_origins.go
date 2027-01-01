package core

import (
	"context"
	"encoding/json"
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
	daemon := false
	for index, text := range texts {
		agents, err := contracts.FindDispatchAgents(*text)
		if err != nil {
			return err
		}
		named[index] = agents
		placed, daemon = append(placed, agents.Placed()...), daemon || agents.NameDaemon()
	}
	for _, actor := range actors {
		daemon = daemon || origins.hidesDaemon(actor)
		if agent, found := placedAgent(actor); found {
			placed = append(placed, agent)
		}
		if agent, found := actingAgent(actor); found {
			placed = append(placed, agent)
		}
	}
	if len(placed) == 0 && !daemon {
		return nil
	}
	if err := origins.ask(ctx, tx, placed); err != nil {
		return err
	}
	hides, names := AgentsHiddenFrom(origins.viewer, origins.seen), NamesDaemonTo(origins.viewer)
	for index, text := range texts {
		*text = named[index].HideOrigins(hides, names)
	}
	for _, actor := range actors {
		if origins.hidesDaemon(actor) {
			if err := hideDaemon(actor, hides, names); err != nil {
				return err
			}
			continue
		}
		if agent, found := placedAgent(actor); found && hides(agent) {
			actor.Origin, actor.Project = nil, nil
			withoutToken(actor.Act)
		}
		if agent, found := actingAgent(actor); found && hides(agent) {
			withoutToken(actor.Act)
		}
	}
	return nil
}

func (origins *StreamOrigins) hidesDaemon(actor *model.Actor) bool {
	return actor != nil && (namesHiddenDaemon(origins.viewer, actor.ID) ||
		actor.Act != nil && namesHiddenDaemon(origins.viewer, actor.Act.Session))
}

func hideDaemon(actor *model.Actor, hides func(contracts.DispatchWorkflowActor) bool, names func(project string) bool) error {
	text, err := json.Marshal(actor)
	if err != nil {
		return err
	}
	agents, err := contracts.FindDispatchAgents(text)
	if err != nil {
		return err
	}
	var shown model.Actor
	if err := json.Unmarshal(agents.HideOrigins(hides, names), &shown); err != nil {
		return err
	}
	*actor = shown
	return nil
}

func placedAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	if actor == nil || actor.Origin == nil && actor.Project == nil && !tellsToken(actor.Act) {
		return contracts.DispatchWorkflowActor{}, false
	}
	return workflowActorOf(actor).NamedAgent()
}

func actingAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	if actor == nil || actor.Kind == "user" || !tellsToken(actor.Act) || actor.Act.Session == "" || actor.Act.Session == actor.ID {
		return contracts.DispatchWorkflowActor{}, false
	}
	return contracts.DispatchWorkflowActor{Kind: "session", ID: actor.Act.Session, Alone: true}, true
}

func tellsToken(act *model.ActorAct) bool {
	return act != nil && (act.TokenID != "" || act.TokenName != "" || len(act.Scopes) > 0)
}

func withoutToken(act *model.ActorAct) {
	if act != nil {
		act.TokenID, act.TokenName, act.Scopes = "", "", nil
	}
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
