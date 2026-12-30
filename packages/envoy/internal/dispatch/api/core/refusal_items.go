package core

import (
	"context"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RefusalItem is a row or an agent that a refusal names. Agent is the agent as the refusal shows it.
type RefusalItem struct {
	Table string                          `json:"table"`
	Kind  string                          `json:"kind,omitempty"`
	ID    string                          `json:"id"`
	Agent contracts.DispatchWorkflowActor `json:"agent,omitzero"`
}

type refusalItemsKey struct{}

type refusalItems struct {
	mu    sync.Mutex
	items []RefusalItem
}

func (noted *refusalItems) add(item RefusalItem) {
	noted.mu.Lock()
	defer noted.mu.Unlock()
	if !slices.Contains(noted.items, item) {
		noted.items = append(noted.items, item)
	}
}

// NoteRefusalItem keeps what a refusal of a keyed request names, so that a repeat can judge it again. It does nothing on
// a request that keeps no answer.
func NoteRefusalItem(ctx context.Context, item RefusalItem) {
	if noted, keyed := ctx.Value(refusalItemsKey{}).(*refusalItems); keyed {
		noted.add(item)
	}
}

// NamedActor is actor as a refusal may name it to ctx's reader, noted as one that the refusal names.
func (s *Server) NamedActor(ctx context.Context, actor model.Actor) (model.Actor, error) {
	if !ViewerHidesRows(ctx) {
		return NamedActorOn(ctx, nil, actor)
	}
	return NamedActorOn(ctx, s.Deps.Store.Pool, actor)
}

// NamedActorOn is NamedActor with its reads on q.
func NamedActorOn(ctx context.Context, q store.Queryer, actor model.Actor) (model.Actor, error) {
	if ViewerHidesRows(ctx) {
		judge, err := judgeAgents(ctx, q, ViewerFrom(ctx), []contracts.DispatchWorkflowActor{workflowActor(actor), agentOfAct(actor)})
		if err != nil {
			return model.Actor{}, err
		}
		actor, _ = judge.shown(actor)
	}
	if actor.Kind == "session" {
		table := "agents"
		if actor.Origin != nil && actor.Origin.SessionTitle != "" {
			table = "titled_agents"
		}
		NoteRefusalItem(ctx, RefusalItem{Table: table, ID: actor.ID, Agent: workflowActor(actor)})
	}
	return actor, nil
}
