package api

import (
	"context"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type refusalItem struct {
	Table string                          `json:"table"`
	Kind  string                          `json:"kind,omitempty"`
	ID    string                          `json:"id"`
	Agent contracts.DispatchWorkflowActor `json:"agent,omitzero"`
}

type refusalItemsKey struct{}

type refusalItems struct {
	mu    sync.Mutex
	items []refusalItem
}

func (noted *refusalItems) add(item refusalItem) {
	noted.mu.Lock()
	defer noted.mu.Unlock()
	if !slices.Contains(noted.items, item) {
		noted.items = append(noted.items, item)
	}
}

func noteRefusalItem(ctx context.Context, item refusalItem) {
	if noted, keyed := ctx.Value(refusalItemsKey{}).(*refusalItems); keyed {
		noted.add(item)
	}
}

func (s *server) namedActor(ctx context.Context, actor model.Actor) (model.Actor, error) {
	if !viewerHidesRows(ctx) {
		return namedActorOn(ctx, nil, actor)
	}
	return namedActorOn(ctx, s.deps.Store.Pool, actor)
}

func namedActorOn(ctx context.Context, q queryer, actor model.Actor) (model.Actor, error) {
	if viewerHidesRows(ctx) {
		viewer := viewerFrom(ctx)
		judge, err := judgeAgents(ctx, q, viewer, []contracts.DispatchWorkflowActor{workflowActor(actor), agentOfAct(actor)})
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
		noteRefusalItem(ctx, refusalItem{Table: table, ID: actor.ID, Agent: workflowActor(actor)})
	}
	return actor, nil
}
