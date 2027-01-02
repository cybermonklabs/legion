package eventkit

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type BlockPasser interface{ PassBlocks() }

func BlockPasserWithin(w http.ResponseWriter) BlockPasser {
	for {
		if layer, found := w.(BlockPasser); found {
			return layer
		}
		wrapper, wraps := w.(interface{ Unwrap() http.ResponseWriter })
		if !wraps {
			return nil
		}
		w = wrapper.Unwrap()
	}
}

func HideDaemon(actor *model.Actor, hides func(contracts.DispatchWorkflowActor) bool, names func(project string) bool) error {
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

func PlacedAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	if actor == nil || actor.Origin == nil && actor.Project == nil && !tellsToken(actor.Act) {
		return contracts.DispatchWorkflowActor{}, false
	}
	return workflowActorOf(actor).NamedAgent()
}

func ActingAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	if actor == nil || actor.Kind == "user" || !tellsToken(actor.Act) || actor.Act.Session == "" || actor.Act.Session == actor.ID {
		return contracts.DispatchWorkflowActor{}, false
	}
	return contracts.DispatchWorkflowActor{Kind: "session", ID: actor.Act.Session, Alone: true}, true
}

func tellsToken(act *model.ActorAct) bool {
	return act != nil && (act.TokenID != "" || act.TokenName != "" || len(act.Scopes) > 0)
}

func WithoutToken(act *model.ActorAct) {
	if act != nil {
		act.TokenID, act.TokenName, act.Scopes = "", "", nil
	}
}
