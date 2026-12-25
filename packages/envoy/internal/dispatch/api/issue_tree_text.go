package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type issueTreeTextSource struct {
	issuetree.Source
	server *server
	query  store.Queryer
	trees  bool
}

func (s *issueTreeTextSource) Children(ctx context.Context, positions []issuetree.Position, limit int) ([]issuetree.Children, error) {
	children, err := s.Source.Children(ctx, positions, limit)
	if err != nil {
		return nil, err
	}
	if err := s.enrich(ctx, func(yield func(*displaymodel.IssueTreeNode) bool) {
		for i := range children {
			for j := range children[i].Rows {
				if !yield(&children[i].Rows[j].Node) {
					return
				}
			}
		}
	}); err != nil {
		return nil, err
	}
	return children, nil
}

func (s *issueTreeTextSource) enrich(ctx context.Context, nodes iter.Seq[*displaymodel.IssueTreeNode]) error {
	reader := s.server.readDisplayTrees(ctx, s.trees)
	var blocks []*displaymodel.IssueTreeNode
	for node := range nodes {
		if node.Kind == "comment" {
			for _, author := range node.Author {
				node.Text = projectStatusComment(ctx, author, node.Text)
			}
		}
		if reader == nil {
			continue
		}
		registerIssueTreeAttributes(reader, node)
		if node.Text == "" {
			continue
		}
		if node.Document != nil {
			blocks = append(blocks, node)
			continue
		}
		reader.textIn(texttrees.ModeOfKind(node.Kind), &node.TextTree, node.Text)
	}
	if err := s.blockTrees(ctx, reader, blocks); err != nil {
		return err
	}
	reader.resolve()
	return nil
}

func registerIssueTreeAttributes(reader *displayTreeReader, node *displaymodel.IssueTreeNode) {
	var fields []string
	switch node.Kind {
	case "constraint":
		fields = []string{"standard", "reference", "measurement", "value", "taken_where"}
	case "risk":
		fields = []string{"heading", "early_warning", "prevention"}
	case "lens":
		fields = []string{"verdict"}
	case "lens_kind", "interaction":
		fields = []string{"words"}
	}
	for _, field := range fields {
		reader.textInto(func(tree json.RawMessage) {
			if node.AttributeTrees == nil {
				node.AttributeTrees = make(map[string]displaymodel.DisplayTree)
			}
			node.AttributeTrees[field] = displaymodel.DisplayTree(tree)
		}, node.Attributes[field])
	}
}

func (s *issueTreeTextSource) blockTrees(ctx context.Context, reader *displayTreeReader, nodes []*displaymodel.IssueTreeNode) error {
	if len(nodes) == 0 {
		return nil
	}
	blocks := make([]refs.DocumentBlock, len(nodes))
	texts := make([]string, len(nodes))
	var nested []refs.DocumentBlock
	for index, node := range nodes {
		blocks[index] = refs.DocumentBlock{ArtifactID: node.Document.ArtifactID, BlockID: node.BlockID}
		texts[index] = node.Text
		if strings.Contains(node.Text, "\n") {
			nested = append(nested, blocks[index])
		}
	}
	outermost, err := refs.IndexedOutermostContainers(ctx, s.query, nested)
	if err != nil {
		return err
	}
	left := placementWorkMax
	placements := containerPlacements(outermost, blocks, texts, &left)
	var documents []string
	var drawn map[string]map[int]drawnText
	for index, node := range nodes {
		placement := placements[index]
		if !placement.ambiguous && !placement.unplaced && !strings.Contains(node.Text, "[^") {
			continue
		}
		if drawn == nil {
			drawn = map[string]map[int]drawnText{}
		}
		artifactID := node.Document.ArtifactID
		if _, held := drawn[artifactID]; !held {
			documents = append(documents, artifactID)
			drawn[artifactID] = map[int]drawnText{}
		}
		drawn[artifactID][index] = drawnText{
			block: blocks[index], text: node.Text, ambiguous: placement.ambiguous, unplaced: placement.unplaced,
		}
	}
	var called map[int]blockTreeSource
	for _, artifactID := range documents {
		stored, err := s.indexedDocument(ctx, artifactID)
		if err != nil {
			return err
		}
		sources, placed, err := documentFootnoteContext(stored, drawn[artifactID], true)
		if err != nil {
			return err
		}
		if called == nil {
			called = map[int]blockTreeSource{}
		}
		for index, source := range sources {
			called[index] = source
		}
		for index, prefix := range placed {
			placements[index].prefix = prefix
		}
	}
	for index, node := range nodes {
		source := called[index]
		source.piece = true
		registerBlockTree(reader, texttrees.ModeOfKind(node.Kind), &node.TextTree,
			withoutPrefix(node.Text, placements[index].prefix), source)
	}
	return nil
}

func (s *issueTreeTextSource) indexedDocument(ctx context.Context, artifactID string) (versions.Stored, error) {
	var version *int
	err := s.query.QueryRow(ctx, `select version from document_block_versions where artifact_id=$1::uuid`, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && version == nil {
		return versions.Stored{}, issuetree.ErrDocumentOrderOwed
	}
	if err != nil {
		return versions.Stored{}, fmt.Errorf("read a tree block's indexed revision: %w", err)
	}
	return documentVersionIn(ctx, s.query, artifactID, *version)
}
