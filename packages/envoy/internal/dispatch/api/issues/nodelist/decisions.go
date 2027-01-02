package nodelist

import (
	"context"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	issuenodes "github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const kindDecision = "decision"

func (read reading) decisions(ctx context.Context) (ops.NodeList, error) {
	server, key := issuenodes.Of(read.Server), read.in.Issue
	owed, err := server.DecisionsIndexOwed(ctx, read.who, key)
	if err != nil {
		return ops.NodeList{}, err
	}
	decisions, err := server.ReadIssueDecisions(ctx, read.who, key, read.in.View != "", read.page.Page)
	if err != nil {
		return ops.NodeList{}, err
	}
	rows := make([]row, len(decisions.Nodes))
	for index, decision := range decisions.Nodes {
		name := refs.TargetName{Node: decision.Node}
		name.Title, name.TitlePiece = decisions.Title(decision.Target, read.Deps.Origins)
		rows[index] = row{target: decision.Target, name: name, holder: decision.Document}
	}
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	if err := server.FillDecisions(ctx, decisions, items, read.ReadDisplayTrees(ctx, read.wantsTrees)); err != nil {
		return ops.NodeList{}, err
	}
	list := pageOf(items, decisions.Total, decisions.Next)
	list.IndexOwed = owed
	return list, nil
}
