package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type lensedTreeRows struct {
	issuetree.Rows
	server *core.Server
	tx     pgx.Tx
	who    model.Actor
	key    string
	trees  bool
}

func (s *lensedTreeRows) Children(ctx context.Context, positions []issuetree.Position, limit int) ([]issuetree.Children, error) {
	sets, err := s.Rows.Children(ctx, positions, limit)
	if err != nil {
		return nil, err
	}
	on := map[refs.Target]string{}
	for _, set := range sets {
		for _, child := range set.Rows {
			if address, named := treeNodeAddress(s.key, child.Node.Kind, child.Node.ID); named {
				on[refs.Target{Kind: child.Node.Kind, ID: child.Node.ID}] = address
			}
		}
	}
	if len(on) == 0 {
		return sets, nil
	}
	lenses, err := graph.LensesOnNodes(ctx, s.tx, s.who, on)
	if err != nil || len(lenses) == 0 {
		return sets, err
	}
	reader := s.server.ReadDisplayTrees(ctx, s.trees)
	for _, set := range sets {
		for index := range set.Rows {
			node := &set.Rows[index].Node
			node.Lenses = lenses[refs.Target{Kind: node.Kind, ID: node.ID}]
			graph.ShapeLenses(reader, node.Lenses)
		}
	}
	reader.Resolve()
	return sets, nil
}

func (s *lensedTreeRows) issueLenses(ctx context.Context) ([]displaymodel.LensRead, error) {
	issue := refs.Target{Kind: graphstore.KindIssue, ID: s.key}
	lenses, err := graph.LensesOnNodes(ctx, s.tx, s.who, map[refs.Target]string{issue: issuetree.ConversationAddress(s.key, graphstore.KindIssue, s.key)})
	if err != nil || len(lenses[issue]) == 0 {
		return nil, err
	}
	reader := s.server.ReadDisplayTrees(ctx, s.trees)
	graph.ShapeLenses(reader, lenses[issue])
	reader.Resolve()
	return lenses[issue], nil
}

func treeNodeAddress(key, kind, id string) (string, bool) {
	switch kind {
	case refs.BlockNodeKind:
		return "", true
	case graphstore.KindConstraint:
		return refs.StoreRef(kind, id), true
	case graphstore.KindIssue:
		return "", false
	}
	address := issuetree.ConversationAddress(key, kind, id)
	return address, address != ""
}
