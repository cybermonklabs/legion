package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type issueTreeTextSource struct {
	issuetree.Rows
	query store.Queryer
	trees bool
	held  indexedRevision
}

type indexedRevision struct {
	artifactID string
	stored     versions.Stored
}

func (s *issueTreeTextSource) Prepare(ctx context.Context, node *displaymodel.IssueTreeNode, allowance int) error {
	if node.Kind == "comment" {
		for _, author := range node.Author {
			node.Text = projectStatusComment(ctx, author, node.Text)
		}
	}
	if !s.trees {
		return nil
	}
	plain, err := issuetree.EncodeWithin(node, allowance)
	if err != nil {
		return err
	}
	left := allowance - len(plain)
	assign := func(field *displaymodel.DisplayTree, markdown string, mode pmdoc.DisplayMode, overhead int, block bool) error {
		if markdown == "" {
			return nil
		}
		if overhead > left {
			return issuetree.ErrNodeTooLarge
		}
		var tree json.RawMessage
		var fits bool
		if block {
			tree, fits, err = s.blockTree(ctx, node, left-overhead)
			if err != nil {
				return err
			}
		} else {
			tree, fits = pmdoc.DisplayJSONBounded(markdown, mode, left-overhead)
		}
		if !fits {
			return issuetree.ErrNodeTooLarge
		}
		left -= overhead + len(tree)
		*field = displaymodel.DisplayTree(tree)
		return nil
	}
	if err := assign(&node.TextTree, node.Text, texttrees.ModeOfKind(node.Kind), len(`,"text_tree":`), node.Document != nil); err != nil {
		return err
	}
	fields := issueTreeProseFields(node.Kind)
	for _, field := range fields {
		markdown := node.Attributes[field]
		if markdown == "" {
			continue
		}
		overhead := len(field) + len(`"":`)
		if len(node.AttributeTrees) == 0 {
			overhead += len(`,"attribute_trees":{}`)
		} else {
			overhead++
		}
		var tree displaymodel.DisplayTree
		if err := assign(&tree, markdown, pmdoc.DisplayLatest, overhead, false); err != nil {
			return err
		}
		if node.AttributeTrees == nil {
			node.AttributeTrees = make(map[string]displaymodel.DisplayTree)
		}
		node.AttributeTrees[field] = tree
	}
	if node.Parent != nil {
		if err := assign(&node.Parent.FirstLineTree, node.Parent.FirstLine, texttrees.ModeOfKind(node.Parent.Kind), len(`,"first_line_tree":`), false); err != nil {
			return err
		}
	}
	if node.Child != nil {
		if err := assign(&node.Child.TitleTree, node.Child.Title, texttrees.ModeOfKind("issue"), len(`,"title_tree":`), false); err != nil {
			return err
		}
		for i := range node.Child.Blockers {
			blocker := &node.Child.Blockers[i]
			if err := assign(&blocker.TitleTree, blocker.Title, texttrees.ModeOfKind("issue"), len(`,"title_tree":`), false); err != nil {
				return err
			}
		}
	}
	return nil
}

func issueTreeProseFields(kind string) []string {
	switch kind {
	case "constraint":
		return []string{"standard", "reference", "measurement", "value", "taken_where"}
	case "risk":
		return []string{"heading", "early_warning", "prevention"}
	case "lens":
		return []string{"verdict"}
	case "lens_kind", "interaction":
		return []string{"words"}
	default:
		return nil
	}
}

func (s *issueTreeTextSource) blockTree(ctx context.Context, node *displaymodel.IssueTreeNode, allowance int) (json.RawMessage, bool, error) {
	block := refs.DocumentBlock{ArtifactID: node.Document.ArtifactID, BlockID: node.BlockID}
	var nested []refs.DocumentBlock
	if strings.Contains(node.Text, "\n") {
		nested = []refs.DocumentBlock{block}
	}
	outermost, err := refs.IndexedOutermostContainers(ctx, s.query, nested)
	if err != nil {
		return nil, false, err
	}
	left := placementWorkMax
	placement := containerPlacements(outermost, []refs.DocumentBlock{block}, []string{node.Text}, &left)[0]
	var source blockTreeSource
	if placement.ambiguous || placement.unplaced || strings.Contains(node.Text, "[^") {
		stored, err := s.indexedDocument(ctx, node.Document.ArtifactID)
		if err != nil {
			return nil, false, err
		}
		called, placed, err := documentFootnoteContext(stored, map[int]drawnText{
			0: {block: block, text: node.Text, ambiguous: placement.ambiguous, unplaced: placement.unplaced},
		}, true)
		if err != nil {
			return nil, false, err
		}
		source = called[0]
		if prefix, found := placed[0]; found {
			placement.prefix = prefix
		}
	}
	source.piece = true
	tree, fits := boundedBlockTree(texttrees.ModeOfKind(node.Kind), withoutPrefix(node.Text, placement.prefix), source, allowance)
	return tree, fits, nil
}

func (s *issueTreeTextSource) indexedDocument(ctx context.Context, artifactID string) (versions.Stored, error) {
	if s.held.artifactID == artifactID {
		return s.held.stored, nil
	}
	var version *int
	err := s.query.QueryRow(ctx, `select version from document_block_versions where artifact_id=$1::uuid`, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && version == nil {
		return versions.Stored{}, issuetree.ErrDocumentOrderOwed
	}
	if err != nil {
		return versions.Stored{}, fmt.Errorf("read a tree block's indexed revision: %w", err)
	}
	stored, err := documentVersionIn(ctx, s.query, artifactID, *version)
	if err != nil {
		return versions.Stored{}, err
	}
	s.held = indexedRevision{artifactID: artifactID, stored: stored}
	return stored, nil
}
