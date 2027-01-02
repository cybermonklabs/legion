package documentkit

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const noRequirementReason = "serves no requirement"

var treeRequirementsSQL = `
	select coalesce(array_agg(n.id order by n.made_at, n.id), '{}'),
	       coalesce(array_agg(n.state = '` + graphstore.StateSettled + `' or exists (
	           select 1 from graph_tuples s
	           where s.from_kind = n.kind and s.from_id = n.id and s.kind = '` + graphstore.AttributeState + `'
	             and s.to_kind = '` + graphstore.KindValue + `' and s.to_id = '` + graphstore.StateSettled + `' and s.asserted)
	           order by n.made_at, n.id), '{}'),
	       coalesce((select a.id::text` + RoleDocumentFrom("a", "", "$1", model.ArtifactRolePlan) + RoleHolderFirst + `), '')
	from graph_nodes n
	where n.kind = '` + graphstore.KindRequirement + `'
	  and n.state in ('` + graphstore.StateProposed + `', '` + graphstore.StateSettled + `')
	  and n.id in (select o.from_id from graph_tuples o
	               where o.to_kind = '` + graphstore.KindIssue + `' and o.to_id = $1 and o.kind = '` + graphstore.TupleOfIssue + `'
	                 and o.from_kind = '` + graphstore.KindRequirement + `')
	  and (select o.to_id from graph_tuples o
	       where o.from_kind = n.kind and o.from_id = n.id and o.kind = '` + graphstore.TupleOfIssue + `'
	         and o.to_kind = '` + graphstore.KindIssue + `' and o.asserted
	       order by o.seq desc limit 1) = $1`

var planTasksSQL = `
	select d.artifact_id::text, d.block_id, d.artifact_id = $2::uuid,
	       coalesce((
	           select true from graph_nodes p
	           where p.kind = '` + refs.StoredKindOf(refs.BlockNodeKind) + `' and p.id = d.node_id
	             and p.state = '` + graphstore.StateProposed + `'
	             and ` + refs.VisibleKindRow(refs.BlockNodeKind, "p", "$3") + `), false),
	       exists (
	           select 1 from block_refs r
	           join document_blocks t on t.node_id = r.to_id and t.type = 'requirement'
	           where r.artifact_id = d.artifact_id and r.block_id = d.block_id
	             and r.kind = 'serves' and r.to_kind = 'block')
	from document_blocks d
	join artifacts a on a.id = d.artifact_id
	where d.type = '` + planTaskBlockType + `' and (a.issue_key = any($1) or d.artifact_id = $2::uuid)
	order by d.artifact_id, d.position nulls last, d.block_id`

type treePlanTask struct {
	artifactID, blockID            string
	ownPlan, proposed, servesBlock bool
	requirements                   []string
}

func (s *Server) withTreeGaps(ctx context.Context, q core.Queryer, who model.Actor, coverage displaymodel.IssueCoverage) (displaymodel.IssueCoverage, error) {
	var ids []string
	var settled []bool
	var plan string
	if err := q.QueryRow(ctx, treeRequirementsSQL, coverage.Issue).Scan(&ids, &settled, &plan); err != nil {
		return displaymodel.IssueCoverage{}, fmt.Errorf("read the requirements of the conversation tree of %s: %w", coverage.Issue, err)
	}
	if len(ids) > 0 && len(coverage.Requirements) == 0 {
		coverage.Gaps = []string{}
	}
	var requirements []string
	for index, id := range ids {
		if settled[index] {
			requirements = append(requirements, id)
		}
	}
	checks, err := checknodes.ServingCounts(ctx, q, requirements)
	if err != nil {
		return displaymodel.IssueCoverage{}, err
	}
	var tasks []treePlanTask
	if plan != "" {
		if tasks, err = s.treePlanTasks(ctx, q, who, coverage.Issue, plan, len(requirements) > 0); err != nil {
			return displaymodel.IssueCoverage{}, err
		}
	}
	planned := map[string]int{}
	for _, task := range tasks {
		if !task.proposed {
			for _, id := range task.requirements {
				planned[id]++
			}
		}
	}
	for _, id := range requirements {
		address := "dispatch://" + graphstore.KindRequirement + "/" + id
		if checks[id] == 0 {
			coverage.Gaps = append(coverage.Gaps, address+" "+NoCheckReason)
		}
		if plan != "" && planned[id] == 0 {
			coverage.Gaps = append(coverage.Gaps, address+" "+noPlanTaskReason)
		}
	}
	for _, task := range tasks {
		if task.ownPlan && !task.proposed && !task.servesBlock && len(task.requirements) == 0 {
			coverage.Gaps = append(coverage.Gaps, task.blockID+" "+noRequirementReason)
		}
	}
	return coverage, nil
}

func (s *Server) treePlanTasks(ctx context.Context, q core.Queryer, who model.Actor, issue, plan string, below bool) ([]treePlanTask, error) {
	issues := []string{}
	if below {
		issues = append(issues, issue)
		descendants, err := refs.IssueDescendants(ctx, q, who, issue)
		if err != nil {
			return nil, err
		}
		if descendants, err = seenDescendants(ctx, q, issue, descendants); err != nil {
			return nil, err
		}
		issues = append(issues, descendants...)
	}
	rows, err := q.Query(ctx, planTasksSQL, issues, plan, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the plan tasks of %v: %w", issues, err)
	}
	tasks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (treePlanTask, error) {
		var task treePlanTask
		err := row.Scan(&task.artifactID, &task.blockID, &task.ownPlan, &task.proposed, &task.servesBlock)
		return task, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the plan tasks of %v: %w", issues, err)
	}
	var documents []string
	for _, task := range tasks {
		counts := !task.proposed && (below || !task.servesBlock)
		if counts && !slices.Contains(documents, task.artifactID) {
			documents = append(documents, task.artifactID)
		}
	}
	for _, document := range documents {
		served := map[string][]string{}
		err := s.TypedBlocksIn(ctx, document, planTaskBlockType, false, func(node *pmdoc.Node, id string, _ TypedBlockTree) {
			for _, value := range blockList(node.Attrs.Block["serves"]) {
				if requirement, ok := pmdoc.RequirementNodeID(value); ok {
					served[id] = append(served[id], requirement)
				}
			}
		})
		if err != nil {
			return nil, err
		}
		for index := range tasks {
			if tasks[index].artifactID == document {
				tasks[index].requirements = served[tasks[index].blockID]
			}
		}
	}
	return tasks, nil
}

func blockList(value any) []string {
	switch values := value.(type) {
	case []string:
		return values
	case []any:
		var out []string
		for _, item := range values {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}
