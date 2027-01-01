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

// treeRequirementsSQL reads the proposed and settled requirements of the conversation tree of the
// issue $1, in the order they were made, whether a person settled each (it is settled, or a change
// of it waits after a settle), and the id of the issue's plan (empty where it has none).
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

// planTasksSQL reads the plan tasks of the plan $2 and of the documents of the issues $1, in each
// document's order: each task's document and id, whether its document is the plan, whether it is a
// proposal (read through the block kind's visibility predicate for the reader $3, so one the reader
// may not see counts as no proposal), and whether its serves names a requirement block.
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

// treePlanTask is a plan task as the coverage of the conversation tree counts it; requirements are
// the requirement nodes its serves names, which only its document's words hold.
type treePlanTask struct {
	artifactID, blockID            string
	ownPlan, proposed, servesBlock bool
	requirements                   []string
}

// withTreeGaps adds the gaps of the issue's conversation tree to its coverage, after those of the
// spec's requirement blocks: each requirement a person settled with no check a person settled
// (`<address> has no check`), and, where the issue has a plan, with no plan task (`<address> has no
// plan task`), in the order the requirements were made; then each task of the issue's plan that is
// no proposal and serves no requirement, block or node (`<task id> serves no requirement`). A check
// whose change waits for a person serves as it was settled; a proposal is no gap and serves
// nothing. The requirements of the tree count in the gaps alone: Requirements lists the spec's
// blocks. An issue whose tree holds a requirement is no issue whose spec marks none.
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

// treePlanTasks reads the plan tasks the tree's coverage counts: those of the issue's plan, and,
// where below asks for the tasks that may serve a settled requirement, those of every document of
// the issue and of each issue below it that the caller sees. The block index holds no serves that
// names a requirement node, so the requirement nodes a task serves are read from the words of each
// document holding a task that counts: a task that is a proposal counts for nothing, and, where
// below is false, one that serves a requirement block is no gap whatever else it serves.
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

// blockList is the values of a block[] attribute of a parsed block, whichever of the two forms the
// parse gave it.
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
