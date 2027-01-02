package documentkit

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	NoRequirementsGap = "the spec marks no requirements"
	NoCheckReason     = "has no check"
	noPlanTaskReason  = "has no plan task"

	checkBlockType    = "check"
	planTaskBlockType = "plan_task"
)

func (s *Server) IssueCoverage(ctx context.Context, q core.Queryer, who model.Actor, issueKey string, trees *texttrees.Reader) (displaymodel.IssueCoverage, error) {
	return s.coverageBy(ctx, q, who, issueKey, []string{checkBlockType, planTaskBlockType}, trees)
}

// CheckCoverage is the issue's coverage by checks alone, and names no document that it is owed plan
// tasks of.
func (s *Server) CheckCoverage(ctx context.Context, q core.Queryer, who model.Actor, issueKey string) (displaymodel.IssueCoverage, error) {
	return s.coverageBy(ctx, q, who, issueKey, []string{checkBlockType}, nil)
}

func (s *Server) coverageBy(ctx context.Context, q core.Queryer, who model.Actor, issueKey string, types []string, trees *texttrees.Reader) (displaymodel.IssueCoverage, error) {
	coverage := displaymodel.IssueCoverage{Issue: issueKey, Requirements: []displaymodel.RequirementCoverage{}, Gaps: []string{}}
	var specRefKey string
	var marked bool
	err := q.QueryRow(ctx, `
		select coalesce((select a.id::text from artifacts a where a.issue_key = $1 and a.is_primary), ''),
		       coalesce((select a.ref_key from artifacts a where a.issue_key = $1 and a.is_primary), ''),
		       exists (select 1`+RoleDocumentFrom("a", "", "$1", model.ArtifactRolePlan)+`),
		       `+graphstore.RequirementsAsNodesSQL("$1::text")+`
	`, issueKey).Scan(&coverage.SpecArtifactID, &specRefKey, &coverage.HasPlan, &marked)
	if err != nil {
		return displaymodel.IssueCoverage{}, fmt.Errorf("read the documents of %s: %w", issueKey, err)
	}
	var blockGaps []string
	if marked {
		blocks, err := s.RequirementBlocksOf(ctx, q, issueKey)
		if err != nil {
			return displaymodel.IssueCoverage{}, err
		}
		for _, block := range blocks {
			blockGaps = append(blockGaps, block.Ref+" is a "+block.Type+" block, not a node")
		}
	}
	if coverage.SpecArtifactID == "" {
		coverage.Gaps = append([]string{NoRequirementsGap}, blockGaps...)
		return coverage, nil
	}
	requirements, err := s.requirementBlocksIn(ctx, coverage.SpecArtifactID, trees)
	if err != nil {
		return displaymodel.IssueCoverage{}, err
	}
	if len(requirements) == 0 {
		coverage.Gaps = append([]string{NoRequirementsGap}, blockGaps...)
		return coverage, nil
	}
	descendants, err := refs.IssueDescendants(ctx, q, who, issueKey)
	if err != nil {
		return displaymodel.IssueCoverage{}, err
	}
	if descendants, err = seenDescendants(ctx, q, issueKey, descendants); err != nil {
		return displaymodel.IssueCoverage{}, err
	}
	batch := &pgx.Batch{}
	states := make(map[string]string, len(requirements))
	served := map[string]servingCounts{}
	queueRequirementStates(batch, who, specRefKey, requirements, states)
	queueServingBlockCounts(batch, who, coverage.SpecArtifactID, requirements, append([]string{issueKey}, descendants...), types, served, &coverage.IndexOwed)
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return displaymodel.IssueCoverage{}, err
	}
	for index := range requirements {
		requirement := &requirements[index]
		requirement.Ref, _ = text.FormatBlockRef(text.Ref{
			Kind: "block", IssueKey: issueKey, ID: "spec", Block: requirement.BlockID,
		})
		counts := served[requirement.BlockID]
		requirement.Checks, requirement.PlanTasks = counts.checks, counts.planTasks
		requirement.State = cmp.Or(states[requirement.BlockID], graphstore.StateLive)
		requirement.Gaps = []string{}
		if requirement.State != graphstore.StateProposed {
			if requirement.Checks == 0 {
				requirement.Gaps = append(requirement.Gaps, NoCheckReason)
			}
			if coverage.HasPlan && requirement.PlanTasks == 0 && slices.Contains(types, planTaskBlockType) {
				requirement.Gaps = append(requirement.Gaps, noPlanTaskReason)
			}
		}
		for _, reason := range requirement.Gaps {
			coverage.Gaps = append(coverage.Gaps, requirement.BlockID+" "+reason)
		}
	}
	coverage.Requirements = requirements
	coverage.Gaps = append(coverage.Gaps, blockGaps...)
	return coverage, nil
}

// RequirementBlock is a requirement or a check block of a current document of an issue.
type RequirementBlock struct {
	Ref  string
	Type string
}

// RequirementBlocksOf lists the requirement and check blocks that each current document of the issue
// holds now, its room's live edits included: by document in creation order, then in document order.
func (s *Server) RequirementBlocksOf(ctx context.Context, q Queryer, issueKey string) ([]RequirementBlock, error) {
	rows, err := q.Query(ctx, `select artifacts.id::text, case when artifacts.is_primary then 'spec' else artifacts.slug end`+
		LiveIssueArtifactsWhere+` and artifacts.kind = 'doc' order by created_at, id`, issueKey)
	if err != nil {
		return nil, fmt.Errorf("list the documents of %s: %w", issueKey, err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Slug string }])
	if err != nil {
		return nil, fmt.Errorf("list the documents of %s: %w", issueKey, err)
	}
	var blocks []RequirementBlock
	for _, document := range documents {
		markdown, err := s.Deps.Docs.Text(ctx, document.ID)
		if err != nil {
			return nil, err
		}
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			return nil, fmt.Errorf("read the blocks of document %s: %w", document.ID, err)
		}
		seen := map[string]bool{}
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			id := node.ID()
			if (node.Type != "requirement" && node.Type != "check") || id == "" || seen[id] {
				return true
			}
			seen[id] = true
			ref, _ := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: issueKey, ID: document.Slug, Block: id})
			blocks = append(blocks, RequirementBlock{Ref: ref, Type: node.Type})
			return true
		})
	}
	return blocks, nil
}

var requirementStatesQuery = `
	select held.id, held.state
	from graph_nodes held
	where held.kind = '` + refs.StoredKindOf(refs.BlockNodeKind) + `' and held.id = any($1)
	  and ` + refs.VisibleKindRow(refs.BlockNodeKind, "held", "$2")

func queueRequirementStates(b *pgx.Batch, who model.Actor, refKey string, requirements []displaymodel.RequirementCoverage, states map[string]string) {
	prefix := refKey + "#"
	ids := make([]string, len(requirements))
	for index, requirement := range requirements {
		ids[index] = prefix + requirement.BlockID
	}
	b.Queue(requirementStatesQuery, ids, refs.VisibilityArg(who)).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				return fmt.Errorf("read the node state of the requirements of %s: %w", refKey, err)
			}
			states[strings.TrimPrefix(id, prefix)] = state
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the node state of the requirements of %s: %w", refKey, err)
		}
		return nil
	})
}

func (s *Server) requirementBlocksIn(ctx context.Context, artifactID string, trees *texttrees.Reader) ([]displaymodel.RequirementCoverage, error) {
	var requirements []displaymodel.RequirementCoverage
	var typedTrees []TypedBlockTree
	err := s.TypedBlocksIn(ctx, artifactID, "requirement", trees != nil, func(node *pmdoc.Node, id string, tree TypedBlockTree) {
		requirements = append(requirements, displaymodel.RequirementCoverage{BlockID: id, Text: requirementText(node)})
		if trees != nil {
			typedTrees = append(typedTrees, tree)
		}
	})
	if err != nil {
		return nil, err
	}
	for index, tree := range typedTrees {
		core.RegisterBlockTree(trees, pmdoc.DisplayLatest, &requirements[index].TextTree, tree.markdown, tree.source)
	}
	return requirements, nil
}

func (s *Server) TypedBlocksIn(ctx context.Context, artifactID, blockType string, trees bool, visit func(node *pmdoc.Node, id string, tree TypedBlockTree)) error {
	markdown, texts, err := TypedBlockMarkdown(ctx, s.Deps.Docs, artifactID, blockType, trees)
	if err != nil {
		return err
	}
	tree, err := ParseTypedBlocks(artifactID, blockType, markdown)
	if err != nil {
		return err
	}
	visitTypedBlocks(tree, blockType, texts, trees, visit)
	return nil
}

func ParseTypedBlocks(artifactID, blockType, markdown string) (*pmdoc.Node, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return nil, fmt.Errorf("read the %s blocks of document %s: %w", blockType, artifactID, err)
	}
	return tree, nil
}

func visitTypedBlocks(tree *pmdoc.Node, blockType string, texts map[string]string, trees bool, visit func(node *pmdoc.Node, id string, tree TypedBlockTree)) {
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != blockType {
			return true
		}
		id := node.ID()
		if id == "" {
			return true
		}
		if _, repeated := seen[id]; repeated {
			return true
		}
		seen[id] = struct{}{}
		var blockTree TypedBlockTree
		if trees {
			source := core.BlockTreeSource{Labels: pmdoc.CalledFootnoteLabels(node), Piece: true}
			var content string
			if whole, held := texts[id]; held {
				content = core.BlockTextContent(whole, true, core.FencePrefix(whole))
			} else {
				content = blockContent(node)
			}
			blockTree = TypedBlockTree{markdown: content, source: source}
		}
		visit(node, id, blockTree)
		return true
	})
}

type TypedBlockTree struct {
	markdown string
	source   core.BlockTreeSource
}

func TypedBlockMarkdown(ctx context.Context, documents docs.API, artifactID, blockType string, trees bool) (string, map[string]string, error) {
	if trees {
		markdown, blocks, err := documents.TextWithBlocks(ctx, artifactID)
		if err == nil {
			texts := map[string]string{}
			for _, block := range blocks {
				if block.Type != blockType {
					continue
				}
				if _, held := texts[block.ID]; !held {
					texts[block.ID] = sliceMarkdown(markdown, block.From, block.To)
				}
			}
			return markdown, texts, nil
		}
		slog.Warn("dispatch: read a document's blocks for its typed blocks' trees", "artifact", artifactID, "type", blockType, "error", docs.LoggedError(err))
	}
	markdown, err := documents.Text(ctx, artifactID)
	return markdown, nil, err
}

func sliceMarkdown(markdown string, from, to int) string {
	if from < 0 || to > len(markdown) || from > to {
		return ""
	}
	return markdown[from:to]
}

type servingCounts struct {
	checks    int
	planTasks int
}

func queueServingBlockCounts(b *pgx.Batch, who model.Actor, specArtifactID string, requirements []displaymodel.RequirementCoverage, issues, types []string, served map[string]servingCounts, owed **displaymodel.IndexOwed) {
	blockIDs := make([]string, len(requirements))
	for index, requirement := range requirements {
		blockIDs[index] = requirement.BlockID
	}
	b.Queue(servingBlockCountsQuery, specArtifactID, blockIDs, issues, refs.VisibilityArg(who), types).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var blockID, blockType *string
			var count *int
			var behind *displaymodel.IndexOwed
			if err := rows.Scan(&blockID, &blockType, &count, &behind); err != nil {
				return fmt.Errorf("read what serves the requirements of %s: %w", specArtifactID, err)
			}
			if blockID == nil || blockType == nil || count == nil {
				*owed = behind
				continue
			}
			counts := served[*blockID]
			if *blockType == checkBlockType {
				counts.checks += *count
			} else {
				counts.planTasks += *count
			}
			served[*blockID] = counts
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read what serves the requirements of %s: %w", specArtifactID, err)
		}
		return nil
	})
}

// servingBlockCountsQuery answers a row for each count, and one row with the documents whose block
// index is behind. One statement reads both, because a pass that ends between two statements would
// leave old counts with no sign that they are old.
var servingBlockCountsQuery = `
	with behind as materialized (
		select a.id, a.issue_key, a.slug, ` + refs.VisibleKind(graphstore.KindArtifact, "a.ref_key", "$4") + ` as named
		from artifacts a
		where a.issue_key = any($3) and a.kind = 'doc' and ` + refs.BlockIndexBehind("a.id") + `
	)
	select t.block_id, s.type, count(*), null::jsonb
	from document_blocks t
	join block_refs r on r.to_kind = 'block' and r.to_id = t.node_id
	join document_blocks s on s.artifact_id = r.artifact_id and s.block_id = r.block_id
	join artifacts a on a.id = r.artifact_id
	where t.artifact_id = $1::uuid and t.block_id = any($2) and t.type = 'requirement'
	  and r.kind = 'serves' and a.issue_key = any($3) and s.type = any($5)
	  and not coalesce((
	      select true from graph_nodes serving
	      where serving.kind = '` + refs.StoredKindOf(refs.BlockNodeKind) + `' and serving.id = s.node_id
	        and serving.state = '` + graphstore.StateProposed + `'
	        and ` + refs.VisibleKindRow(refs.BlockNodeKind, "serving", "$4") + `), false)
	group by t.block_id, s.type
	union all
	select null, null, null, ` + refs.IndexOwed(`(
		select * from behind where behind.id = $1::uuid or `+refs.MayHoldBlocks("behind.id", "$5::text[]")+`
	)`)
