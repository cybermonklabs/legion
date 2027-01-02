package issues

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type IssueTreeTextSource struct {
	issuetree.Rows
	Query store.Queryer                `json:"-" dispatch:"private"`
	Trees bool                         `json:"-" dispatch:"private"`
	Below *documentkit.ServedBelowOnce `json:"-" dispatch:"private"`
	held  heldDocument
}

type heldDocument struct {
	artifactID string
	stored     versions.Stored
}

func (s *IssueTreeTextSource) Prepare(ctx context.Context, node *displaymodel.IssueTreeNode, allowance int) error {
	if s.Below != nil && node.Kind == refs.BlockNodeKind && node.Supertag == "requirement" && node.Document != nil {
		checks, err := s.Below.Of(ctx, node.ID)
		if err != nil {
			return err
		}
		node.DescendantChecks = checks
	}
	if !s.Trees {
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
	fields := IssueTreeProseFields(node.Kind)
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
	for index := range node.DescendantChecks {
		check := &node.DescendantChecks[index]
		if err := assign(&check.TextTree, check.Text, texttrees.ModeOfKind(refs.BlockNodeKind), len(`,"text_tree":`), false); err != nil {
			return err
		}
	}
	return nil
}

func IssueTreeProseFields(kind string) []string {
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

func (s *IssueTreeTextSource) blockTree(ctx context.Context, node *displaymodel.IssueTreeNode, allowance int) (json.RawMessage, bool, error) {
	block := refs.DocumentBlock{ArtifactID: node.Document.ArtifactID, BlockID: node.BlockID}
	var nested []refs.DocumentBlock
	if strings.Contains(node.Text, "\n") {
		nested = []refs.DocumentBlock{block}
	}
	outermost, err := refs.OutermostContainersAt(ctx, s.Query, nested, node.Document.TextVersion)
	if err != nil {
		return nil, false, err
	}
	left := graphkit.PlacementWorkMax
	placement := graphkit.ContainerPlacements(outermost, []refs.DocumentBlock{block}, []string{node.Text}, &left)[0]
	var source core.BlockTreeSource
	if placement.Ambiguous || placement.Unplaced || strings.Contains(node.Text, "[^") {
		stored, err := s.documentOf(ctx, node)
		if err != nil {
			return nil, false, err
		}
		called, placed, err := graphkit.DocumentFootnoteContext(ctx, stored, map[int]graphkit.DrawnText{
			0: {Block: block, Text: node.Text, Ambiguous: placement.Ambiguous, Unplaced: placement.Unplaced},
		}, true)
		if err != nil {
			return nil, false, err
		}
		source = called[0]
		if prefix, found := placed[0]; found {
			placement.Prefix = prefix
		}
	}
	source.Piece = true
	tree, fits := core.BoundedBlockTree(texttrees.ModeOfKind(node.Kind), core.WithoutPrefix(node.Text, placement.Prefix), source, allowance)
	return tree, fits, nil
}

func (s *IssueTreeTextSource) documentOf(ctx context.Context, node *displaymodel.IssueTreeNode) (versions.Stored, error) {
	artifactID, version := node.Document.ArtifactID, node.Document.TextVersion
	if s.held.artifactID == artifactID && s.held.stored.Number == version {
		return s.held.stored, nil
	}
	stored, err := core.DocumentVersionIn(ctx, s.Query, artifactID, version)
	if err != nil {
		return versions.Stored{}, err
	}
	s.held = heldDocument{artifactID: artifactID, stored: stored}
	return stored, nil
}
