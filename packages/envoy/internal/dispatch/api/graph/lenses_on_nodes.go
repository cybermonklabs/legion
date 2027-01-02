package graph

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// LensesUnderDepth is how many lenses deep LensesOnNodes reads below a node: its own lenses are the
// first.
const LensesUnderDepth = 8

type reachedNode struct {
	node    refs.Target
	address string
}

// LensesOnNodes reads, for each node that on names, the lenses who may see whose part_of names the node,
// and beside them, in the same list, each lens whose part_of names one of those lenses or one of
// their findings or risks, and so on, to LensesUnderDepth lenses deep. Each lens is whole, as GET
// /api/v2/lenses lists it, and each list is in the order the lenses were invoked, so a lens comes
// after the one it stands on. on maps each node to the address a lens on it names it by, which is
// the on of each of its own lenses; an empty address names the node by the Ref refs gives it, read only
// for a node that holds a lens. A node with no lens has no entry. One statement reads the
// lenses of each depth for all the nodes, and one the findings and one the risks of those lenses.
func LensesOnNodes(ctx context.Context, q store.Queryer, who model.Actor, on map[refs.Target]string) (map[refs.Target][]displaymodel.LensRead, error) {
	ctx = refs.WithResultNodes(ctx)
	viewer := refs.VisibilityArg(who)
	ends := make(map[graphkit.StoredEnd]reachedNode, len(on))
	for node, address := range on {
		ends[graphkit.StoredEnd{Kind: node.Kind, Id: node.ID}] = reachedNode{node: node, address: address}
	}
	rows, under := map[string]*lensRow{}, map[string]reachedNode{}
	parts := newLensParts()
	for depth := 0; depth < LensesUnderDepth && len(ends) > 0; depth++ {
		var kinds, ids []string
		for end := range ends {
			endKinds, endIDs := refs.EndsAt(end.Kind, end.Id)
			kinds, ids = append(kinds, endKinds...), append(ids, endIDs...)
		}
		slices.Sort(kinds)
		slices.Sort(ids)
		placed, err := scanLensRows(q.Query(ctx, lensesOnNodeQuery, slices.Compact(kinds), slices.Compact(ids), graphstore.StateGone, viewer))
		if err != nil {
			return nil, err
		}
		var read []string
		for index := range placed {
			row := &placed[index]
			end, found := ends[row.parent]
			if _, held := rows[row.id]; held || !found {
				continue
			}
			rows[row.id], under[row.id] = row, end
			read = append(read, row.id)
		}
		if len(read) == 0 {
			break
		}
		if err := parts.read(ctx, q, viewer, read); err != nil {
			return nil, err
		}
		ends = make(map[graphkit.StoredEnd]reachedNode, len(read))
		for _, id := range read {
			node := under[id].node
			ends[graphkit.StoredEnd{Kind: graphstore.KindLens, Id: id}] = reachedNode{node: node, address: rows[id].read.Address}
			for _, standing := range parts.standing[id] {
				ends[standing.at] = reachedNode{node: node, address: standing.address}
				if standing.at.Kind == graphstore.KindLensBlock {
					ends[graphkit.StoredEnd{Kind: refs.BlockNodeKind, Id: standing.at.Id}] = reachedNode{node: node, address: standing.address}
				}
			}
		}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	resolved, err := resolveLensNodes(ctx, q, who, parts.checkTargets())
	if err != nil {
		return nil, err
	}
	if err := addressUnnamedNodes(ctx, q, who, under); err != nil {
		return nil, err
	}
	ordered := make([]*lensRow, 0, len(rows))
	for _, row := range rows {
		ordered = append(ordered, row)
	}
	slices.SortFunc(ordered, invokedBefore)
	lenses := map[refs.Target][]displaymodel.LensRead{}
	for _, row := range ordered {
		end := under[row.id]
		lenses[end.node] = append(lenses[end.node], parts.whole(row, addressOrNull(end.address), resolved))
	}
	return lenses, nil
}

func addressUnnamedNodes(ctx context.Context, q store.Queryer, who model.Actor, under map[string]reachedNode) error {
	var unnamed []refs.Target
	for _, end := range under {
		if end.address == "" && !slices.Contains(unnamed, end.node) {
			unnamed = append(unnamed, end.node)
		}
	}
	if len(unnamed) == 0 {
		return nil
	}
	nodes, err := refs.Nodes(ctx, q, who, unnamed)
	if err != nil {
		return err
	}
	for id, end := range under {
		if end.address == "" {
			end.address = nodes[end.node].Ref
			under[id] = end
		}
	}
	return nil
}

// ShapeLenses registers the texts of each lens with reader, which gives each its display tree once
// it resolves.
func ShapeLenses(reader *texttrees.Reader, lenses []displaymodel.LensRead) {
	for index := range lenses {
		shapeLens(reader, &lenses[index])
	}
}
