package graph

import (
	"context"
	"fmt"
	"maps"
	"slices"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var constraintsByIDQuery = `
	select held.id,
	       held.attributes->>'` + graphstore.AttributeStandard + `', held.attributes->>'` + graphstore.AttributeReference + `',
	       held.attributes->>'` + graphstore.AttributeMeasurement + `', held.attributes->>'` + graphstore.AttributeValue + `',
	       held.attributes->>'` + graphstore.AttributeTakenWhere + `'
	from graph_nodes held
	where held.kind = '` + graphstore.KindConstraint + `' and held.id = any($1) and held.state <> $2
	  and ` + refs.VisibleKindRow(graphstore.KindConstraint, "held", "$3")

type nodeFill struct {
	ctx   context.Context
	q     store.Queryer
	who   model.Actor
	trees *texttrees.Reader
	items map[string]map[string][]*ops.Node
}

// FillNodes reads into each lens, risk, finding and constraint of items the object of its kind, and
// leaves every other item alone. trees holds the address of each text from then on, so the caller moves no
// item before it resolves them.
func (s *Server) FillNodes(ctx context.Context, who model.Actor, items []ops.Node, trees *texttrees.Reader) error {
	fill := nodeFill{ctx: ctx, q: s.Deps.Store.Pool, who: who, trees: trees, items: map[string]map[string][]*ops.Node{}}
	for index := range items {
		item := &items[index]
		if item.State == graphstore.StateGone {
			continue
		}
		if fill.items[item.Kind] == nil {
			fill.items[item.Kind] = map[string][]*ops.Node{}
		}
		fill.items[item.Kind][item.ID] = append(fill.items[item.Kind][item.ID], item)
	}
	for _, kind := range []struct {
		name string
		read func(ids []string) error
	}{
		{ops.KindLens, fill.lenses}, {ops.KindRisk, fill.risks}, {ops.KindFinding, fill.findings}, {ops.KindConstraint, fill.constraints},
	} {
		for ids := range slices.Chunk(slices.Sorted(maps.Keys(fill.items[kind.name])), lensReadBatch) {
			if err := kind.read(ids); err != nil {
				return err
			}
		}
	}
	return nil
}

func (fill nodeFill) lenses(ids []string) error {
	viewer := refs.VisibilityArg(fill.who)
	rows, err := scanLensRows(fill.q.Query(fill.ctx, lensesByIDQuery, ids, graphstore.StateGone, viewer))
	if err != nil {
		return err
	}
	findings, risks, checks, err := lensChildren(fill.ctx, fill.q, viewer, ids)
	if err != nil {
		return err
	}
	targets := make([]refs.Target, len(ids))
	for index, id := range ids {
		targets[index] = refs.Target{Kind: graphstore.KindLens, ID: id}
	}
	resolved, err := fill.nodes(append(targets, checkTargets(checks)...))
	if err != nil {
		return err
	}
	for _, row := range rows {
		for _, item := range fill.items[ops.KindLens][row.id] {
			lens := &ops.Lens{
				On:      parentAddress(resolved[refs.Target{Kind: graphstore.KindLens, ID: row.id}].Parent),
				Verdict: row.read.Verdict, TriggeredBy: row.read.TriggeredBy, Triggered: row.read.Triggered,
				Findings: make([]ops.LensFinding, len(findings[row.id])), Risks: make([]ops.LensRisk, len(risks[row.id])),
			}
			fill.trees.TextOf(&lens.VerdictTree, lens.Verdict)
			if kind := row.read.Kind; kind != nil {
				lens.Kind = &ops.LensKind{ID: kind.ID, Words: kind.Words}
				fill.trees.Text(&lens.Kind.WordsTree, kind.Words)
			}
			for index, finding := range findings[row.id] {
				lens.Findings[index] = ops.LensFinding{
					Address: finding.Address, Text: finding.Text, Rank: finding.Rank, State: finding.State, Visibility: finding.Visibility,
				}
				fill.trees.Text(&lens.Findings[index].TextTree, finding.Text)
			}
			for index, risk := range risks[row.id] {
				lens.Risks[index] = ops.LensRisk{Address: risk.Address, State: risk.State, Visibility: risk.Visibility}
				fill.risk(&lens.Risks[index].Risk, row.id, risk, checks[risk.Address], resolved)
			}
			item.Lens = lens
		}
	}
	return nil
}

func (fill nodeFill) risks(ids []string) error {
	type held struct {
		lens string
		risk riskRead
	}
	risks, checks := map[string]held{}, map[string][]string{}
	rows, err := fill.q.Query(fill.ctx, risksByIDQuery, ids, graphstore.StateGone, refs.VisibilityArg(fill.who))
	if err := scanRisks(rows, err, func(lens, id string, risk riskRead, prevented []string) {
		risks[id], checks[risk.Address] = held{lens, risk}, prevented
	}); err != nil {
		return err
	}
	resolved, err := fill.nodes(checkTargets(checks))
	if err != nil {
		return err
	}
	for id, read := range risks {
		for _, item := range fill.items[ops.KindRisk][id] {
			item.Risk = &ops.Risk{}
			fill.risk(item.Risk, read.lens, read.risk, checks[read.risk.Address], resolved)
		}
	}
	return nil
}

func (fill nodeFill) risk(risk *ops.Risk, lens string, read riskRead, checks []string, resolved map[refs.Target]model.GraphNode) {
	risk.Heading, risk.EarlyWarning, risk.Prevention = read.Heading, read.EarlyWarning, read.Prevention
	risk.Lens, risk.PreventedBy = graphkit.LensAddress(lens), []string{}
	for _, check := range checks {
		if node := resolved[refs.Target{Kind: refs.BlockNodeKind, ID: check}]; node.Ref != "" {
			risk.PreventedBy = append(risk.PreventedBy, node.Ref)
		}
	}
	fill.trees.Text(&risk.HeadingTree, risk.Heading)
	fill.trees.Text(&risk.EarlyWarningTree, risk.EarlyWarning)
	fill.trees.Text(&risk.PreventionTree, risk.Prevention)
}

func (fill nodeFill) findings(ids []string) error {
	rows, err := fill.q.Query(fill.ctx, findingsByIDQuery, ids, graphstore.StateGone, refs.VisibilityArg(fill.who))
	return scanFindings(rows, err, func(lens, id string, finding lensFindingRead) {
		for _, item := range fill.items[ops.KindFinding][id] {
			item.Finding = &ops.Finding{Text: finding.Text, Rank: finding.Rank, Lens: graphkit.LensAddress(lens)}
			fill.trees.Text(&item.Finding.TextTree, finding.Text)
		}
	})
}

func (fill nodeFill) constraints(ids []string) error {
	rows, err := fill.q.Query(fill.ctx, constraintsByIDQuery, ids, graphstore.StateGone, refs.VisibilityArg(fill.who))
	if err != nil {
		return fmt.Errorf("read constraints: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var read ops.Constraint
		if err := rows.Scan(&id, &read.Standard, &read.Reference, &read.Measurement, &read.Value, &read.TakenWhere); err != nil {
			return fmt.Errorf("scan a constraint: %w", err)
		}
		for _, item := range fill.items[ops.KindConstraint][id] {
			constraint := read
			item.Constraint = &constraint
			fill.trees.TextOf(&constraint.StandardTree, constraint.Standard)
			fill.trees.TextOf(&constraint.ReferenceTree, constraint.Reference)
			fill.trees.TextOf(&constraint.MeasurementTree, constraint.Measurement)
			fill.trees.TextOf(&constraint.ValueTree, constraint.Value)
			fill.trees.TextOf(&constraint.TakenWhereTree, constraint.TakenWhere)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read constraints: %w", err)
	}
	return nil
}

func (fill nodeFill) nodes(targets []refs.Target) (map[refs.Target]model.GraphNode, error) {
	resolved := make(map[refs.Target]model.GraphNode, len(targets))
	for batch := range slices.Chunk(targets, lensReadBatch) {
		held, err := refs.Nodes(fill.ctx, fill.q, fill.who, batch)
		if err != nil {
			return nil, err
		}
		maps.Copy(resolved, held)
	}
	return resolved, nil
}

func checkTargets(checks map[string][]string) []refs.Target {
	var targets []refs.Target
	for _, ids := range checks {
		for _, id := range ids {
			targets = append(targets, refs.Target{Kind: refs.BlockNodeKind, ID: id})
		}
	}
	return targets
}
