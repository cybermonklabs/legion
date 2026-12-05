package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// coverage.go answers what each requirement of an issue's spec lacks. The requirements are the
// `requirement` nodes of the issue's tree in the tree's own order (issueCoverage). A
// requirement has a check when a `check` node of that issue or of any descendant issue, at any
// status, names it in `serves`, and a plan task when a `plan_task` node of that set does; the
// descendants are read with refs.IssueDescendants, the server's one recursive `child_of` subtree
// walk. The missing-plan-task gap is named only once the issue has a plan. A requirement whose
// node state is proposed is a question still open (spec requirement r-proposed), so it raises
// neither gap here and the approval request's answer names none for it; one at settled or live is
// counted as every requirement is, and one at overtaken is closed with its subtree (R7 of the
// issue-tree spec), so it raises neither gap either. A check or a plan task counts where it is
// live: one whose node is proposed is a question still open and one at overtaken is closed, so
// neither serves anything and its requirement is counted without it, while a live one counts
// whatever state a node above it holds (servingNodeSQL). An issue that is a view on its ancestor's
// spec (docs.ViewOf) holds no requirement of its own: its coverage lists the requirements of that
// ancestor's tree that a check of the view, or of an issue under it, serves, each counted over what
// the view and the issues under it hold. A requirement node of the view's
// own tree - one that reached it through its room, as a block a person pasted in the browser,
// since every write route refuses one - is listed as no requirement of the view and raises no
// missing check or plan task: it is named in the gaps alone, as a requirement on a view, so it is
// moved into the ancestor's spec. While a document of the issue owes its block index the counts
// may not hold what serves a requirement yet, so no requirement lacks a check or a plan task then:
// the gaps name each such document instead (owedGap, spec requirement r-owed-coverage). Nothing is
// ever refused for a gap: three readers show it — the route below for the Spec tab, `dispatch read
// --issue`, which prints each gap after `Coverage: `, and an approval request's answer, which
// names the missing checks alone, and the owed documents in their place.

// noRequirementsGap is the one gap line a spec that marks no requirement answers, in place of a
// line per requirement. noCheckReason and noPlanTaskReason are what one requirement lacks, as
// RequirementCoverage.Gaps carries it, and viewRequirementReason what a requirement block of a
// view is; a document-level gap line is the requirement's block id and one of these, which is
// what noCheckGap builds.
const (
	noRequirementsGap     = "the spec marks no requirements"
	noCheckReason         = "has no check"
	noPlanTaskReason      = "has no plan task"
	viewRequirementReason = "is a requirement on a view"
)

// GET /api/v1/issues/{key}/coverage  (any authenticated caller)
//
// What each requirement of the issue's spec lacks. An issue with no spec, or a spec that marks
// no requirements, answers no requirements and the single gap line. A caller that sent
// `Dispatch-Trees: 1` is given each requirement's whole content as its text_tree.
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
	coverage, _, err := s.issueCoverage(r.Context(), s.deps.Store.Pool, who, issueKey, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees.resolve()
	WriteJSON(w, http.StatusOK, coverage)
}

// issueCoverage answers what each requirement node of the issue's tree lacks, read over the
// tuples, and the gap line of each document of the issue that owes its block index (owedGap), which
// the answer's gaps hold wherever it covers a requirement and an approval request's answer carries
// in place of the missing checks (approvalCoverage). The requirements are the requirement nodes of
// the issue's tree in the tree's own order, each the reader may see. What serves each is read by
// walking serves inbound from the requirement (servesInto, over graph_tuples_as_of_in), so a check
// serving three requirements is listed once under each of them; a node of the issue or of an issue
// under it serves where it is live, whatever state a node above it holds, and a proposed or an
// overtaken one serves nothing (servingNodeSQL). A requirement no live check serves is a gap; one no
// check of which holds a passing result against the words the check holds now is unproven - a check
// holding no result, holding only a fail, or holding a pass recorded against a text sum it no
// longer holds - and a retracted result counts as none; one a check proves is proved. A requirement
// whose node or a node above it in the walk is overtaken, whatever that node's kind - a block, an
// ask, a comment, a message, a lens, the issue's own node, a question by its ask node's state, its
// `:::ask` block's included (readTreeRequirements) - is closed with its subtree: it lists no gap
// and no proof row, and it still counts the checks and the plan tasks that serve it, since the
// count is a fact and closed means only that no gap is listed. A proposed requirement is a question
// still open and raises no gap.
//
// On an issue that is a view (docs.ViewOf, read with the walk: IssueTree.ViewOf) the read lists
// the requirement nodes of the ancestor's tree, in that tree's order, that a check of the view or
// of an issue under it serves, each read over what the view and the issues under it hold; and it
// names each requirement node of the view's own tree, unless it is closed, in the one line
// `<block id> is a requirement on a view` of the gaps, with no entry among the requirements. A
// block the block index has not reached has no node, so the read answers it once that index runs.
// While a document of the issue owes its block index, the read names it among OwedDocuments and
// raises no missing check or plan task, and its gaps hold that document's line in their place
// (owedGap). Every caller reads on the pool, outside any transaction, so it sends no
// `set local jit = off` (refs.TurnJITOff), which would change nothing there.
func (s *server) issueCoverage(ctx context.Context, q queryer, who model.Actor, issueKey string, trees *displayTreeReader) (model.IssueCoverage, []string, error) {
	coverage := model.IssueCoverage{Issue: issueKey, Requirements: []model.RequirementCoverage{}, Gaps: []string{}}
	// The issue's spec, whether it has a plan and the documents that owe their block index, with
	// their gap lines (queueOwedDocuments), in one batch.
	var owedGaps []string
	batch := &pgx.Batch{}
	batch.Queue(`
		select coalesce((select a.id::text from artifacts a where a.issue_key = $1 and a.is_primary), ''),
		       (`+issueQueryDocumentSQL("$1", graphstore.QueryPlan)+`) is not null
	`, issueKey).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&coverage.SpecArtifactID, &coverage.HasPlan); err != nil {
			return fmt.Errorf("read the documents of %s: %w", issueKey, err)
		}
		return nil
	})
	queueOwedDocuments(batch, issueKey, func(document model.OwedDocument, name string) {
		coverage.OwedDocuments = append(coverage.OwedDocuments, document)
		owedGaps = append(owedGaps, owedGap(name, document.Version))
	})
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return model.IssueCoverage{}, nil, err
	}
	owed := len(owedGaps) > 0
	tree, err := docs.WalkIssueTree(ctx, q, issueKey, refs.TreeCut{})
	if err != nil {
		return model.IssueCoverage{}, nil, err
	}
	own, err := readTreeRequirements(ctx, q, who, tree)
	if err != nil {
		return model.IssueCoverage{}, nil, err
	}
	if tree.ViewOf == "" && len(own.visible) == 0 {
		coverage.Gaps = []string{noRequirementsGap}
		return coverage, owedGaps, nil
	}
	issues, err := coverageIssues(ctx, q, who, issueKey)
	if err != nil {
		return model.IssueCoverage{}, nil, err
	}
	if tree.ViewOf == "" {
		requirements, texts, err := s.coverTreeRequirements(ctx, q, who, issueKey, own, issues, coverage.HasPlan, false, owed)
		if err != nil {
			return model.IssueCoverage{}, nil, err
		}
		coverage.Requirements, coverage.Gaps = requirements, append(requirementGaps(requirements), owedGaps...)
		registerTreeTexts(trees, coverage.Requirements, texts)
		return coverage, owedGaps, nil
	}
	above, err := docs.WalkIssueTree(ctx, q, tree.ViewOf, refs.TreeCut{})
	if err != nil {
		return model.IssueCoverage{}, nil, err
	}
	ancestor, err := readTreeRequirements(ctx, q, who, above)
	if err != nil {
		return model.IssueCoverage{}, nil, err
	}
	requirements, texts, err := s.coverTreeRequirements(ctx, q, who, tree.ViewOf, ancestor, issues, coverage.HasPlan, true, owed)
	if err != nil {
		return model.IssueCoverage{}, nil, err
	}
	coverage.Requirements = append(coverage.Requirements, requirements...)
	coverage.Gaps = append(requirementGaps(coverage.Requirements), owedGaps...)
	for _, target := range own.visible {
		if !own.closed(target) {
			_, blockID, _ := strings.Cut(target.ID, "#")
			coverage.Gaps = append(coverage.Gaps, blockID+" "+viewRequirementReason)
		}
	}
	if len(coverage.Requirements) == 0 && len(own.visible) == 0 {
		coverage.Gaps = []string{noRequirementsGap}
	}
	registerTreeTexts(trees, coverage.Requirements, texts)
	return coverage, owedGaps, nil
}

// owedDocumentsStatement reads each document of the issue $1 - each artifact it holds, its tree
// artifact among them - that owes its block index by either mark the block-index reconciliation
// lists a document by (docs' owedDocuments): its document_block_versions.version null, or
// store_owed_at set, with the number of its newest markdown version, 0 where it holds none, and
// its name, in the order the documents were made.
const owedDocumentsStatement = `
	select a.id::text, coalesce((select max(v.number) from artifact_versions v where v.artifact_id = a.id and v.markdown is not null), 0), a.name
	from artifacts a
	join document_block_versions b on b.artifact_id = a.id
	where a.issue_key = $1 and (b.version is null or b.store_owed_at is not null)
	order by a.created_at, a.id`

// queueOwedDocuments queues, in b, the read of the documents of the issue issueKey that owe their
// block index (owedDocumentsStatement), and once the batch is read hands owe each of them in the
// order the documents were made, with its name, which the coverage read writes its gap line with
// (owedGap). The tree read, the decisions read and the coverage read each queue it in a batch of
// reads they make anyway, so it costs none of them a round trip.
func queueOwedDocuments(b *pgx.Batch, issueKey string, owe func(document model.OwedDocument, name string)) {
	b.Queue(owedDocumentsStatement, issueKey).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var document model.OwedDocument
			var name string
			if err := rows.Scan(&document.ArtifactID, &document.Version, &name); err != nil {
				return fmt.Errorf("read the documents of %s that owe their block index: %w", issueKey, err)
			}
			owe(document, name)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the documents of %s that owe their block index: %w", issueKey, err)
		}
		return nil
	})
}

// owedGap is the gap line of a document of the issue that owes its block index, named by its name
// and the version whose blocks wait (spec requirement r-owed-coverage). Until the block-index
// reconciliation indexes it, the counts of what serves each requirement may not hold what the
// document holds, so the coverage read and an approval request's answer write this line in place
// of every missing check and plan task, and draw no requirement as lacking one from an index that
// is owed.
func owedGap(name string, version int) string {
	return name + " version " + strconv.Itoa(version) + " is still being indexed; its coverage shows once that ends."
}

// coverageIssues is the issue issueKey and every issue below it that who may see
// (refs.IssueDescendants): the issues whose checks and plan tasks serve its coverage.
func coverageIssues(ctx context.Context, q queryer, who model.Actor, issueKey string) ([]string, error) {
	descendants, err := refs.IssueDescendants(ctx, q, who, issueKey)
	if err != nil {
		return nil, err
	}
	return append([]string{issueKey}, descendants...), nil
}

// requirementGaps is the gap line of each gap of each of requirements, in their order: the
// requirement's block id and the reason.
func requirementGaps(requirements []model.RequirementCoverage) []string {
	gaps := []string{}
	for _, requirement := range requirements {
		for _, reason := range requirement.Gaps {
			gaps = append(gaps, requirement.BlockID+" "+reason)
		}
	}
	return gaps
}

// noCheckGap is the gap line a requirement with no check earns, written in one place: the
// route's gap list, which builds it from the requirement's own reason, and the approval
// request's answer (missingCheckGaps) carry the same words.
func noCheckGap(blockID string) string {
	return blockID + " " + noCheckReason
}

// missingCheckGaps is the gap lines an approval request's answer carries: one per requirement
// with no check, as its own gaps say (coverTreeRequirements), and never a missing plan task, even
// where the issue already has a plan; then owedGaps, the line of each document of the issue that
// owes its block index, which the route's gaps hold too and while which no requirement lacks a
// check. A requirement at proposed is a question still open and carries none, as the route's gaps
// carry none for it. A spec that marks no requirements carries the one line that says so, as the
// route does, so the approver is told that too; a spec every requirement of which has a check,
// with no document owed, carries none.
func missingCheckGaps(coverage model.IssueCoverage, owedGaps []string) []string {
	if len(coverage.Requirements) == 0 {
		return []string{noRequirementsGap}
	}
	gaps := []string{}
	for _, requirement := range coverage.Requirements {
		if slices.Contains(requirement.Gaps, noCheckReason) {
			gaps = append(gaps, noCheckGap(requirement.BlockID))
		}
	}
	return append(gaps, owedGaps...)
}

// typedBlocksIn walks the live markdown of one document and hands visit each block of blockType
// in document order, with its block id. The markdown is read live and parsed; nothing is
// written. A rendering can repeat an id; the block index keys one row per id, and so does this,
// so only the first holder of an id is visited. The readers of a document's typed blocks read it
// by this rule: the result writer's check attributes (checkBlockAttributes), through typedBlocksIn
// on the live document, and the checks of a Verification document at a cut
// (checkBlocksOfRendering), through its second half, visitTypedBlocks, over the stored version the
// cut reads. The coverage read takes a spec's requirements from the store (readTreeRequirements).
//
// When trees is true, visit is handed what the block's text_tree is read from (typedBlockTree),
// and the zero typedBlockTree otherwise. The markdown is blockTextContent of the block's text as
// the block index stores it: the block's slice of the document's markdown, between the byte range
// the document read itself gives for the block (docs.Service.TextWithBlocks), as refs.PlanBlocks
// cuts it. GET /api/v1/reference-targets and GET /api/v2/reference-targets read a block's tree
// from that stored text, so the results read takes the same text through the same rule. The
// source's labels are the footnotes the block's node calls that the document defines outside it
// (pmdoc.CalledFootnoteLabels), which each read registers the markdown with (registerBlockTree):
// one block answers one tree in every read, a typed block in a quote included, whose content is
// cut once the prefix its closing fence carries, the quote's `>`, is taken off its lines
// (fencePrefix), and a call of such a footnote reads in it as the reference the document holds.
// The ranges come with the markdown from that one read, which serves both from the read cache
// without a render where it can (typedBlockMarkdown); a block the read gives no range for answers
// the block's own content (blockContent).
func (s *server) typedBlocksIn(ctx context.Context, artifactID, blockType string, trees bool, visit func(node *pmdoc.Node, id string, tree typedBlockTree)) error {
	markdown, texts, err := s.typedBlockMarkdown(ctx, artifactID, blockType, trees)
	if err != nil {
		return err
	}
	return visitTypedBlocks(artifactID, blockType, markdown, texts, trees, visit)
}

// visitTypedBlocks parses markdown, a rendering of document artifactID, and hands visit each block
// of blockType in it as typedBlocksIn says. texts is the text the block index stores for each
// block, by id, which the content visit is handed when trees is true is cut from
// (typedBlockTree); a block it holds no text for answers its own content.
func visitTypedBlocks(artifactID, blockType, markdown string, texts map[string]string, trees bool, visit func(node *pmdoc.Node, id string, tree typedBlockTree)) error {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return fmt.Errorf("read the %s blocks of document %s: %w", blockType, artifactID, err)
	}
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != blockType {
			return true
		}
		id, _ := node.Attrs[pmdoc.BlockIDAttr].(string)
		if id == "" {
			return true
		}
		if _, repeated := seen[id]; repeated {
			return true
		}
		seen[id] = struct{}{}
		var blockTree typedBlockTree
		if trees {
			source := blockTreeSource{labels: pmdoc.CalledFootnoteLabels(node)}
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
	return nil
}

// typedBlockTree is what typedBlocksIn hands visit for the text_tree of one typed block, which its
// caller registers once its rows stop growing (registerBlockTree): markdown, the content the tree
// is read from, and source, what the tree is read with beside that content (blockTreeSource).
type typedBlockTree struct {
	markdown string
	source   blockTreeSource
}

// typedBlockMarkdown is the live markdown of one document and, when trees is true, the text the
// block index stores for each block of blockType in it, by id: the block's slice of that markdown
// between the byte range the same read gives for it (docs.Service.TextWithBlocks). The read lists
// blocks in document order, so the text kept for an id is its first holder's, the block
// typedBlocksIn visits. When trees is false the document is read with Text alone.
//
// A read with blocks that fails is logged, and the document is read again with Text and given no
// text at all, so every block answers its own content: a value inside a block that no block token
// can encode refuses TextWithBlocks and not Text, and such a document still answers its blocks'
// words. A failure Text meets as well is answered with Text's error.
func (s *server) typedBlockMarkdown(ctx context.Context, artifactID, blockType string, trees bool) (string, map[string]string, error) {
	if trees {
		markdown, blocks, err := s.deps.Docs.TextWithBlocks(ctx, artifactID)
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
		slog.Warn("dispatch: read a document's blocks for its typed blocks' trees", "artifact", artifactID, "type", blockType, "error", err)
	}
	markdown, err := s.deps.Docs.Text(ctx, artifactID)
	return markdown, nil, err
}

// sliceMarkdown is markdown[from:to] held to the string's own bounds: a block range the document
// read gives lies inside it, and a range that does not answers "" rather than panicking.
func sliceMarkdown(markdown string, from, to int) string {
	if from < 0 || to > len(markdown) || from > to {
		return ""
	}
	return markdown[from:to]
}

// approvalCoverage is the coverage an approval request's answer carries for the document id
// names, read for who, the requester, and whether that coverage could not be read. The gaps are
// the issue's, when that document is the issue's spec (isSpecDocument), and none for any other
// document: its missing checks, or while a document of the issue owes its block index, that
// document's line in their place (missingCheckGaps).
// It is read before the request opens its transaction, so no owner lock is held across it. Nothing
// the lock protects is settled here - the coverage is a report the answer carries, and a gap
// refuses nothing.
//
// A coverage read that fails does not fail the request: it is logged here, the request is
// recorded as it was before the answer carried any coverage at all, and unread says the answer
// could not count the gaps rather than that it found none. Reading the document itself is the
// request's error, as it is inside the transaction.
func (s *server) approvalCoverage(ctx context.Context, q queryer, who model.Actor, id string) (gaps []string, unread bool, err error) {
	artifact, err := s.loadArtifact(ctx, q, id)
	if err != nil {
		return nil, false, err
	}
	if !isSpecDocument(artifact) {
		return []string{}, false, nil
	}
	coverage, owedGaps, err := s.issueCoverage(ctx, q, who, *artifact.IssueKey, nil)
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", artifact.ID, "error", err)
		return []string{}, true, nil
	}
	return missingCheckGaps(coverage, owedGaps), false, nil
}
