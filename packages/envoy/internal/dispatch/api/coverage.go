package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	noRequirementsGap = "the spec marks no requirements"
	noCheckReason     = "has no check"
	noPlanTaskReason  = "has no plan task"
)

func (s *server) getIssueCoverage(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	issueKey := r.PathValue("key")
	if err := s.requireIssueExists(r.Context(), issueKey); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	coverage, err := s.issueCoverage(r.Context(), s.deps.Store.Pool, who, issueKey, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees.resolve()
	WriteJSON(w, http.StatusOK, coverage)
}

func (s *server) issueCoverage(ctx context.Context, q queryer, who model.Actor, issueKey string, trees *displayTreeReader) (displaymodel.IssueCoverage, error) {
	coverage := displaymodel.IssueCoverage{Issue: issueKey, Requirements: []displaymodel.RequirementCoverage{}, Gaps: []string{}}
	specRefKey, err := s.readCoverageDocuments(ctx, q, &coverage, trees)
	if err != nil {
		return displaymodel.IssueCoverage{}, err
	}
	_, historical := asof.CutFrom(ctx)
	var authored []refs.ConversationProjectionNode
	if !historical {
		viewer, err := access.Resolve(ctx, q, who)
		if err != nil {
			return displaymodel.IssueCoverage{}, err
		}
		who.Viewer = &viewer
		authored, err = s.conversationReads.Projection(ctx, q, who, issueKey, graphstore.KindRequirement)
		if err != nil {
			return displaymodel.IssueCoverage{}, err
		}
	}
	issues := []string{issueKey}
	if len(coverage.Requirements)+len(authored) > 0 {
		descendants, err := refs.IssueDescendants(ctx, q, who, issueKey)
		if err != nil {
			return displaymodel.IssueCoverage{}, err
		}
		if descendants, err = seenDescendants(ctx, q, issueKey, descendants); err != nil {
			return displaymodel.IssueCoverage{}, err
		}
		issues = append(issues, descendants...)
	}
	if len(coverage.Requirements) != 0 {
		if err := countDocumentCoverage(ctx, q, who, &coverage, specRefKey, issues); err != nil {
			return displaymodel.IssueCoverage{}, err
		}
	}
	if !historical && (len(authored) != 0 || coverage.HasPlan) {
		if err := s.appendConversationCoverage(ctx, q, who, &coverage, trees, authored, issues); err != nil {
			return displaymodel.IssueCoverage{}, err
		}
	}
	return coverage, nil
}

func (s *server) readCoverageDocuments(ctx context.Context, q queryer, coverage *displaymodel.IssueCoverage, trees *displayTreeReader) (string, error) {
	issueKey := coverage.Issue
	var specRefKey string
	err := q.QueryRow(ctx, `
		select coalesce((select a.id::text from artifacts a where a.issue_key = $1 and a.is_primary), ''),
		       coalesce((select a.ref_key from artifacts a where a.issue_key = $1 and a.is_primary), ''),
		       exists (select 1 from artifacts a where a.issue_key = $1 and `+aliasedPlanRole+`)
	`, issueKey).Scan(&coverage.SpecArtifactID, &specRefKey, &coverage.HasPlan)
	if err != nil {
		return "", fmt.Errorf("read the documents of %s: %w", issueKey, err)
	}
	if coverage.SpecArtifactID == "" {
		coverage.Gaps = []string{noRequirementsGap}
		return "", nil
	}
	requirements, err := s.requirementBlocksIn(ctx, coverage.SpecArtifactID, trees)
	if err != nil {
		return "", err
	}
	if len(requirements) == 0 {
		coverage.Gaps = []string{noRequirementsGap}
		return specRefKey, nil
	}
	coverage.Requirements = requirements
	return specRefKey, nil
}

func countDocumentCoverage(ctx context.Context, q queryer, who model.Actor, coverage *displaymodel.IssueCoverage, specRefKey string, issues []string) error {
	requirements, issueKey := coverage.Requirements, coverage.Issue
	batch := &pgx.Batch{}
	states := make(map[string]string, len(requirements))
	served := map[string]servingCounts{}
	queueRequirementStates(batch, who, specRefKey, requirements, states)
	queueServingBlockCounts(batch, who, coverage.SpecArtifactID, requirements, issues, served)
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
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
				requirement.Gaps = append(requirement.Gaps, noCheckReason)
			}
			if coverage.HasPlan && requirement.PlanTasks == 0 {
				requirement.Gaps = append(requirement.Gaps, noPlanTaskReason)
			}
		}
		for _, reason := range requirement.Gaps {
			coverage.Gaps = append(coverage.Gaps, requirement.BlockID+" "+reason)
		}
	}
	return nil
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

func noCheckGap(blockID string) string {
	return blockID + " " + noCheckReason
}

func missingCheckGaps(coverage displaymodel.IssueCoverage) []string {
	if len(coverage.Requirements) == 0 {
		return []string{noRequirementsGap}
	}
	gaps := []string{}
	for _, requirement := range coverage.Requirements {
		if requirement.Checks == 0 && requirement.State != graphstore.StateProposed {
			id := requirement.BlockID
			if strings.HasPrefix(requirement.Ref, "dispatch://requirement/") {
				id = requirement.Ref
			}
			gaps = append(gaps, noCheckGap(id))
		}
	}
	return gaps
}

func (s *server) requirementBlocksIn(ctx context.Context, artifactID string, trees *displayTreeReader) ([]displaymodel.RequirementCoverage, error) {
	var requirements []displaymodel.RequirementCoverage
	var typedTrees []typedBlockTree
	err := s.typedBlocksIn(ctx, artifactID, "requirement", trees != nil, func(node *pmdoc.Node, id string, tree typedBlockTree) {
		requirements = append(requirements, displaymodel.RequirementCoverage{BlockID: id, Text: blockWords(node)})
		if trees != nil {
			typedTrees = append(typedTrees, tree)
		}
	})
	if err != nil {
		return nil, err
	}
	for index, tree := range typedTrees {
		registerBlockTree(trees, pmdoc.DisplayLatest, &requirements[index].TextTree, tree.markdown, tree.source)
	}
	return requirements, nil
}

func (s *server) typedBlocksIn(ctx context.Context, artifactID, blockType string, trees bool, visit func(node *pmdoc.Node, id string, tree typedBlockTree)) error {
	markdown, texts, err := typedBlockMarkdown(ctx, s.deps.Docs, artifactID, blockType, trees)
	if err != nil {
		return err
	}
	tree, err := parseTypedBlocks(artifactID, blockType, markdown)
	if err != nil {
		return err
	}
	visitTypedBlocks(tree, blockType, texts, trees, visit)
	return nil
}

func parseTypedBlocks(artifactID, blockType, markdown string) (*pmdoc.Node, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return nil, fmt.Errorf("read the %s blocks of document %s: %w", blockType, artifactID, err)
	}
	return tree, nil
}

func visitTypedBlocks(tree *pmdoc.Node, blockType string, texts map[string]string, trees bool, visit func(node *pmdoc.Node, id string, tree typedBlockTree)) {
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
		var blockTree typedBlockTree
		if trees {
			source := blockTreeSource{labels: pmdoc.CalledFootnoteLabels(node), piece: true}
			var content string
			if whole, held := texts[id]; held {
				content = blockTextContent(whole, true, fencePrefix(whole))
			} else {
				content = blockContent(node)
			}
			blockTree = typedBlockTree{markdown: content, source: source}
		}
		visit(node, id, blockTree)
		return true
	})
}

type typedBlockTree struct {
	markdown string
	source   blockTreeSource
}

func typedBlockMarkdown(ctx context.Context, documents docs.API, artifactID, blockType string, trees bool) (string, map[string]string, error) {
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

func queueServingBlockCounts(b *pgx.Batch, who model.Actor, specArtifactID string, requirements []displaymodel.RequirementCoverage, issues []string, served map[string]servingCounts) {
	blockIDs := make([]string, len(requirements))
	for index, requirement := range requirements {
		blockIDs[index] = requirement.BlockID
	}
	b.Queue(servingBlockCountsQuery, specArtifactID, blockIDs, issues, refs.VisibilityArg(who)).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var blockID, blockType string
			var count int
			if err := rows.Scan(&blockID, &blockType, &count); err != nil {
				return fmt.Errorf("read what serves the requirements of %s: %w", specArtifactID, err)
			}
			counts := served[blockID]
			if blockType == "check" {
				counts.checks += count
			} else {
				counts.planTasks += count
			}
			served[blockID] = counts
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read what serves the requirements of %s: %w", specArtifactID, err)
		}
		return nil
	})
}

var servingBlockCountsQuery = `
	select t.block_id, s.type, count(*)
	from document_blocks t
	join block_refs r on r.to_kind = 'block' and r.to_id = t.node_id
	join document_blocks s on s.artifact_id = r.artifact_id and s.block_id = r.block_id
	join artifacts a on a.id = r.artifact_id
	where t.artifact_id = $1::uuid and t.block_id = any($2) and t.type = 'requirement'
	  and r.kind = 'serves' and a.issue_key = any($3) and s.type in ('check', 'plan_task')
	  and not coalesce((
	      select true from graph_nodes serving
	      where serving.kind = '` + refs.StoredKindOf(refs.BlockNodeKind) + `' and serving.id = s.node_id
	        and serving.state = '` + graphstore.StateProposed + `'
	        and ` + refs.VisibleKindRow(refs.BlockNodeKind, "serving", "$4") + `), false)
	group by t.block_id, s.type`

func (s *server) approvalCoverage(ctx context.Context, q queryer, who model.Actor, id string) (gaps []string, unread bool, err error) {
	artifact, err := s.loadArtifact(ctx, q, id)
	if err != nil {
		return nil, false, err
	}
	if !isSpecDocument(artifact) {
		return []string{}, false, nil
	}
	coverage, err := s.issueCoverage(ctx, q, who, *artifact.IssueKey, nil)
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", artifact.ID, "error", docs.LoggedError(err))
		return []string{}, true, nil
	}
	return missingCheckGaps(coverage), false, nil
}
