package nodelist

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	issueConstraints = `
	select held.id from (
		` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindConstraint+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + graphstore.KindConstraint + `' and held.id = placed.from_id
	where placed.asserted and held.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindConstraint, "held", "$3")

	issueLenses = standingLenses("$3") + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "held", "$4")

	issueRisks    = lensChildrenOfIssue(graphstore.KindRisk, graphstore.KindRisk, "true")
	issueFindings = lensChildrenOfIssue(refs.BlockNodeKind, graphstore.KindLensBlock, graphstore.FindingIDSQL("held.id"))
)

func standingLenses(viewer string) string {
	return `
	select held.id from graph_nodes held
	where held.kind = '` + graphstore.KindLens + `' and held.state <> $2
	  and (held.project_key is null or held.project_key = (select i.project_key from issues i where i.key = $1))
	  and ` + refs.StandingIssueSQL(`held.kind`, `held.id`, viewer) + ` = $1`
}

func lensChildrenOfIssue(stored, kind, own string) string {
	return `
	with standing as materialized (` + standingLenses("$3") + `)
	select held.id from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and t.to_id = any(array(select id from standing)) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+stored+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + stored + `' and held.id = placed.from_id
	where placed.asserted and ` + own + ` and held.state <> $2 and ` + refs.VisibleKindRow(kind, "held", "$4")
}

func (read reading) ofIssue(ctx context.Context) (ops.NodeList, error) {
	key := read.in.Issue
	found, sees, err := core.ReadSightRow(asof.WithoutCut(ctx), read.StoreOf(ctx).Pool, routing.ProjectPathIssue, core.StepPath{"key": key}, *read.who.Viewer)
	if err != nil {
		return ops.NodeList{}, err
	}
	if !found || !sees {
		return ops.NodeList{}, apicode.Refuse(apicode.IssueNotFound, "issue not found")
	}
	visible := refs.VisibilityArg(read.who)
	viewer, err := refs.ViewerArg(read.who)
	if err != nil {
		return ops.NodeList{}, err
	}
	var targets []refs.Target
	switch read.in.Kind {
	case "":
		targets, err = issues.Of(read.Server).ProposedNodes(ctx, read.who, key)
	case kindDecision:
		return read.decisions(ctx)
	case ops.KindConstraint:
		targets, err = read.members(ctx, graphstore.KindConstraint, issueConstraints, key, graphstore.StateGone, visible)
	case ops.KindLens:
		targets, err = read.members(ctx, graphstore.KindLens, issueLenses, key, graphstore.StateGone, viewer, visible)
	case ops.KindRisk:
		targets, err = read.members(ctx, graphstore.KindRisk, issueRisks, key, graphstore.StateGone, viewer, visible)
	case ops.KindFinding:
		targets, err = read.members(ctx, graphstore.KindLensBlock, issueFindings, key, graphstore.StateGone, viewer, visible)
	}
	if err != nil {
		return ops.NodeList{}, err
	}
	return read.listed(ctx, targets)
}

func (read reading) onNode(ctx context.Context) (ops.NodeList, error) {
	if _, err := graphkit.ParseRequestRef(read.in.On, text.Origins{}); err != nil {
		return ops.NodeList{}, misread(onNode, err)
	}
	ids, named, err := graph.LensesOn(ctx, read.StoreOf(ctx).Pool, read.who, read.in.On)
	if err != nil {
		return ops.NodeList{}, err
	}
	list, err := read.listed(ctx, targetsOf(graphstore.KindLens, ids))
	if err != nil || named == "" {
		return list, err
	}
	for _, item := range list.Items {
		if item.Lens != nil && item.Lens.On == nil {
			item.Lens.On = &named
		}
	}
	return list, nil
}

func (read reading) members(ctx context.Context, kind, statement string, arguments ...any) ([]refs.Target, error) {
	rows, err := read.StoreOf(ctx).Pool.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, fmt.Errorf("read the nodes of the kind %s of %s: %w", kind, read.in.Issue, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the nodes of the kind %s of %s: %w", kind, read.in.Issue, err)
	}
	return targetsOf(kind, ids), nil
}

func targetsOf(kind string, ids []string) []refs.Target {
	targets := make([]refs.Target, len(ids))
	for index, id := range ids {
		targets[index] = refs.Target{Kind: kind, ID: id}
	}
	return targets
}
