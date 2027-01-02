package nodes

import (
	"context"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const kindDecision = "decision"

func (read reading) decisions(ctx context.Context) (ops.NodeList, error) {
	server, key := issues.Of(read.Server), read.in.Issue
	owed, err := server.DecisionsIndexOwed(ctx, read.who, key)
	if err != nil {
		return ops.NodeList{}, err
	}
	decisions, err := server.ReadIssueDecisions(ctx, read.who, key, read.in.View != "")
	if err != nil {
		return ops.NodeList{}, err
	}
	rows := make([]row, len(decisions.Nodes))
	for index, decision := range decisions.Nodes {
		rows[index] = row{target: decision.Target, name: refs.TargetName{Node: decision.Node}, holder: decision.Document}
	}
	total := len(rows)
	rows, next := keyset.Sort(read.page.Page, rows, row.place)
	for index := range rows {
		name := &rows[index].name
		name.Line, name.LinePiece = decisions.Title(rows[index].target, read.Deps.Origins)
	}
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	if err := server.FillDecisions(ctx, decisions, items, read.ReadDisplayTrees(ctx, read.wantsTrees)); err != nil {
		return ops.NodeList{}, err
	}
	list := pageOf(items, total, next)
	list.IndexOwed = owed
	return list, nil
}
