package core

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func ApprovalReferenceID(kind, id string) string {
	if kind == "ask" {
		return id
	}
	if kind == "ask_block" {
		if itemKind, askID, _, valid := refs.ParseItemBlockNode(id); valid && itemKind == refs.ItemAsk {
			return askID
		}
	}
	return ""
}

func HiddenApprovalReferenceRequesters(ctx context.Context, q Queryer, ids []string) (map[string]model.Actor, error) {
	if len(ids) == 0 || !ViewerHidesRows(ctx) {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, a.author
		from asks a
		where a.id = `+CanonicalIDs("$1")+` and a.kind = 'approval'
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read approval reference attribution: %w", err)
	}
	requesters := make(map[string]model.Actor)
	var id string
	var author model.Actor
	if _, err := pgx.ForEachRow(rows, []any{&id, &author}, func() error {
		requesters[id], author = author, model.Actor{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read approval reference attribution: %w", err)
	}
	hides, err := HiddenActorsOf(ctx, q, slices.Collect(maps.Values(requesters))...)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(requesters, func(_ string, requester model.Actor) bool { return !hides(requester) })
	return requesters, nil
}

// ProjectApprovalReferenceNodes puts Dispatch in the place of a hidden agent that asked for an approval, on each node of it.
func ProjectApprovalReferenceNodes(ctx context.Context, q Queryer, nodes []*model.GraphNode) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	var ids []string
	for _, node := range nodes {
		if id := ApprovalReferenceID(node.Kind, node.ID); id != "" {
			ids = append(ids, id)
		}
	}
	hidden, err := HiddenApprovalReferenceRequesters(ctx, q, ids)
	if err != nil || len(hidden) == 0 {
		return err
	}
	project := func(actors []model.Actor, requester model.Actor) []model.Actor {
		if !slices.ContainsFunc(actors, func(actor model.Actor) bool { return actor.SameAs(requester) }) {
			return actors
		}
		actors = slices.Clone(actors)
		for i, actor := range actors {
			if actor.SameAs(requester) {
				actors[i] = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
		}
		return actors
	}
	for _, node := range nodes {
		if requester, held := hidden[ApprovalReferenceID(node.Kind, node.ID)]; held {
			node.MadeBy = project(node.MadeBy, requester)
			node.ChangedBy = project(node.ChangedBy, requester)
		}
	}
	return nil
}

// ProjectApprovalReferenceLinks is ProjectApprovalReferenceNodes for the node at the other end of each link.
func ProjectApprovalReferenceLinks(ctx context.Context, q Queryer, links []model.ReferenceLink) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	nodes := make([]*model.GraphNode, len(links))
	for i := range links {
		nodes[i] = &links[i].Node
	}
	return ProjectApprovalReferenceNodes(ctx, q, nodes)
}
