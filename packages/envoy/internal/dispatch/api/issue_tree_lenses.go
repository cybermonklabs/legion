package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type recordedRows struct {
	issuetree.Rows
	read      map[issuetree.Position]issuetree.Children
	replay    bool
	reasoning treeReasoning
}

func (s *recordedRows) Children(ctx context.Context, positions []issuetree.Position, limit int) ([]issuetree.Children, error) {
	sets := make([]issuetree.Children, len(positions))
	recorded := s.replay
	for index, position := range positions {
		set, found := s.read[position]
		recorded = recorded && found
		sets[index] = set
	}
	if !recorded {
		var err error
		if sets, err = s.Rows.Children(ctx, positions, limit); err != nil {
			return nil, err
		}
		if s.read == nil {
			s.read = map[issuetree.Position]issuetree.Children{}
		}
		for index, position := range positions {
			s.read[position] = sets[index]
		}
	}
	if s.replay {
		for _, set := range sets {
			for index := range set.Rows {
				s.reasoning.attach(&set.Rows[index].Node)
			}
		}
	}
	return sets, nil
}

func (s *recordedRows) targets(key string, nodes []displaymodel.IssueTreeNode) (map[refs.Target]string, []refs.Target) {
	lensed, read := map[refs.Target]bool{}, map[refs.Target]bool{}
	for _, set := range s.read {
		for _, row := range set.Rows {
			target := refs.Target{Kind: row.Node.Kind, ID: row.Node.ID}
			lensed[target], read[target] = lensed[target] || row.Lensed, read[target] || row.Readings
		}
	}
	lensOn := map[refs.Target]string{}
	var readingOn []refs.Target
	for _, node := range nodes {
		target := refs.Target{Kind: node.Kind, ID: node.ID}
		if lensed[target] {
			lensOn[target] = treeNodeAddress(key, node.Kind, node.ID)
		}
		if read[target] {
			readingOn = append(readingOn, target)
		}
	}
	return lensOn, readingOn
}

func treeNodeAddress(key, kind, id string) string {
	switch kind {
	case graphstore.KindConstraint, graphstore.KindRisk:
		return refs.StoreRef(kind, id)
	case graphstore.KindLens:
		return graphkit.LensAddress(id)
	case graphstore.KindLensBlock:
		if lens, block, finding := graphstore.ParseFindingID(id); finding {
			return refs.BlockRef(graphkit.LensAddress(lens), block)
		}
		return ""
	}
	return issuetree.ConversationAddress(key, kind, id)
}

func (s *server) childIssueLenses(who model.Actor, trees bool) apiissues.ChildLenses {
	return func(ctx context.Context, q store.Queryer, keys []string) (map[string][]displaymodel.LensRead, error) {
		on := make(map[refs.Target]string, len(keys))
		for _, key := range keys {
			on[refs.Target{Kind: graphstore.KindIssue, ID: key}] = issuetree.ConversationAddress(key, graphstore.KindIssue, key)
		}
		lenses, err := graph.LensesOnNodes(ctx, q, who, on)
		if err != nil || len(lenses) == 0 {
			return nil, err
		}
		reader := s.ReadDisplayTrees(ctx, trees)
		byKey := make(map[string][]displaymodel.LensRead, len(lenses))
		for target, list := range lenses {
			graph.ShapeLenses(reader, list)
			byKey[target.ID] = list
		}
		reader.Resolve()
		return byKey, nil
	}
}
