package graph

import (
	"cmp"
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

func lensesPlacedOnSQL(kindExpr, idExpr string) string {
	return `select placed_tuple.from_id, placed_tuple.to_kind, placed_tuple.to_id from (
			` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.to_kind, t.to_id, t.asserted`,
		`t.to_kind = `+kindExpr+` and t.to_id = `+idExpr+` and t.kind = '`+graphstore.TuplePartOf+`'
				and t.from_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) placed_tuple
		join graph_nodes step on step.kind = '` + graphstore.KindLens + `' and step.id = placed_tuple.from_id
		where placed_tuple.asserted and step.state <> $4 and ` + refs.VisibleKindRow(graphstore.KindLens, "step", "$5") + `
			and ` + refs.StandingReadableSQL(graphstore.KindLens, "step.id", "$6")
}

func standingUnderLensSQL(idExpr string) string {
	return `select '` + graphstore.KindLens + `'::text as kind, ` + idExpr + ` as id
		union all
		select standing_end.kind, part.from_id
		from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and t.to_id = `+idExpr+` and t.kind = '`+graphstore.TuplePartOf+`'
				and t.from_kind in ('`+refs.BlockNodeKind+`', '`+graphstore.KindRisk+`') and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) part
		join graph_nodes part_row on part_row.kind = part.from_kind and part_row.id = part.from_id
		cross join lateral unnest(case when part.from_kind = '` + graphstore.KindRisk + `' then array['` + graphstore.KindRisk + `']
			else array['` + graphstore.KindLensBlock + `', '` + refs.BlockNodeKind + `'] end) standing_end (kind)
		where part.asserted and part_row.state <> $4 and (
			part.from_kind = '` + graphstore.KindRisk + `' and ` + refs.VisibleKindRow(graphstore.KindRisk, "part_row", "$5") + `
			or part.from_kind = '` + refs.BlockNodeKind + `' and ` + graphstore.FindingIDSQL("part.from_id") + `
				and ` + refs.VisibleKindRow(graphstore.KindLensBlock, "part_row", "$5") + `)`
}

var lensesUnderNodesQuery = `
	with recursive under (root, id, to_kind, to_id) as (
		select asked.root, placed.from_id, placed.to_kind, placed.to_id
		from unnest($1::int[], $2::text[], $3::text[]) asked (root, kind, id)
		cross join lateral (` + lensesPlacedOnSQL(`asked.kind`, `asked.id`) + `) placed
		union
		select under.root, placed.from_id, placed.to_kind, placed.to_id
		from under
		cross join lateral (` + standingUnderLensSQL(`under.id`) + `) standing
		cross join lateral (` + lensesPlacedOnSQL(`standing.kind`, `standing.id`) + `) placed
	)` + lensRowsStatement(`placed.root`, `under placed
	join graph_nodes held on held.kind = '`+graphstore.KindLens+`' and held.id = placed.id`, `true`, ``, "$4", "$5", "$6")

func pairedEnds(kind, id string) (kinds, ids []string) {
	if kind == graphstore.KindLensBlock {
		return []string{kind, refs.BlockNodeKind}, []string{id, id}
	}
	kinds, ids = refs.EndsAt(kind, id)
	if len(ids) == len(kinds) {
		return kinds, ids
	}
	paired := make([]string, len(kinds))
	for index := range kinds {
		paired[index] = ids[min(index, len(ids)-1)]
	}
	return kinds, paired
}

// LensesOnNodes reads, for each node that on names, the lenses the reader may see whose part_of
// names the node, and beside them, in the same list, each lens whose part_of names one of those
// lenses or one of their findings or risks, and so on, however deep they stand. Each lens is whole,
// as GET /api/v2/lenses lists it, and each list is in the order the lenses were invoked, so a lens
// comes after the one it stands on. A lens whose own row or whose node at the foot of its placements
// the reader may not read is in no list and in no lens's triggered_by or triggered. on maps each
// node to the address a lens on it names it by, which is the on of each of its own lenses; an empty
// address names the node by the Ref refs gives it, read only for a node that holds a lens. A node
// with no lens has no entry. One statement reads every lens under every node, keyed by each node's
// kind and id together, and one statement each reads the findings and the risks of those lenses.
func LensesOnNodes(ctx context.Context, q store.Queryer, who model.Actor, on map[refs.Target]string) (map[refs.Target][]displaymodel.LensRead, error) {
	if len(on) == 0 {
		return nil, nil
	}
	ctx = refs.WithResultNodes(ctx)
	reader, err := refs.ViewerArg(who)
	if err != nil {
		return nil, err
	}
	viewer := refs.VisibilityArg(who)
	nodes := make([]refs.Target, 0, len(on))
	for node := range on {
		nodes = append(nodes, node)
	}
	slices.SortFunc(nodes, func(a, b refs.Target) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID)) })
	var roots []int32
	var kinds, ids []string
	for index, node := range nodes {
		endKinds, endIDs := pairedEnds(node.Kind, node.ID)
		for at := range endKinds {
			roots, kinds, ids = append(roots, int32(index)), append(kinds, endKinds[at]), append(ids, endIDs[at])
		}
	}
	rows, err := q.Query(ctx, lensesUnderNodesQuery, roots, kinds, ids, graphstore.StateGone, viewer, reader)
	placed, err := scanLensRowsOf(rows, err, true)
	if err != nil || len(placed) == 0 {
		return nil, err
	}
	var lensIDs []string
	held := map[int32]bool{}
	for index := range placed {
		lensIDs = append(lensIDs, placed[index].id)
		held[placed[index].root] = true
	}
	slices.Sort(lensIDs)
	parts := newLensParts()
	if err := parts.read(ctx, q, viewer, slices.Compact(lensIDs)); err != nil {
		return nil, err
	}
	resolved, err := resolveLensNodes(ctx, q, who, parts.checkTargets())
	if err != nil {
		return nil, err
	}
	addresses, err := addressedNodes(ctx, q, who, nodes, on, held)
	if err != nil {
		return nil, err
	}
	rows := make([]*lensRow, len(placed))
	for index := range placed {
		rows[index] = &placed[index]
	}
	slices.SortStableFunc(rows, invokedBefore)
	lenses := map[refs.Target][]displaymodel.LensRead{}
	for _, row := range rows {
		node := nodes[row.root]
		address := standingAddress(row.parent)
		if row.parent == (graphkit.StoredEnd{Kind: node.Kind, Id: node.ID}) || address == "" {
			address = addresses[row.root]
		}
		lenses[node] = append(lenses[node], parts.whole(row, addressOrNull(address), resolved))
	}
	return lenses, nil
}

func standingAddress(parent graphkit.StoredEnd) string {
	switch {
	case parent.Kind == graphstore.KindLens:
		return graphkit.LensAddress(parent.Id)
	case parent.Kind == graphstore.KindRisk:
		return refs.StoreRef(graphstore.KindRisk, parent.Id)
	case parent.Kind == graphstore.KindLensBlock || parent.Kind == refs.BlockNodeKind:
		if lens, block, finding := graphstore.ParseFindingID(parent.Id); finding {
			return refs.BlockRef(graphkit.LensAddress(lens), block)
		}
	}
	return ""
}

func addressedNodes(ctx context.Context, q store.Queryer, who model.Actor, nodes []refs.Target, on map[refs.Target]string, held map[int32]bool) (map[int32]string, error) {
	addresses := make(map[int32]string, len(held))
	var unnamed []refs.Target
	for root := range held {
		addresses[root] = on[nodes[root]]
		if addresses[root] == "" {
			unnamed = append(unnamed, nodes[root])
		}
	}
	if len(unnamed) == 0 {
		return addresses, nil
	}
	resolved, err := resolveLensNodes(ctx, q, who, unnamed)
	if err != nil {
		return nil, err
	}
	for root := range held {
		if addresses[root] == "" {
			addresses[root] = resolved[nodes[root]].Ref
		}
	}
	return addresses, nil
}

// ShapeLenses registers the texts of each lens with reader, which gives each its display tree once
// it resolves.
func ShapeLenses(reader *texttrees.Reader, lenses []displaymodel.LensRead) {
	for index := range lenses {
		shapeLens(reader, &lenses[index])
	}
}
