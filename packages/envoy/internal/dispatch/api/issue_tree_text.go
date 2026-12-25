package api

import (
	"context"
	"fmt"
	"strings"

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
}

func (s *issueTreeTextSource) Children(ctx context.Context, positions []issuetree.Position, limit int) ([]issuetree.Children, error) {
	children, err := s.Source.Children(ctx, positions, limit)
	if err != nil {
		return nil, err
	}
	reader := s.server.readDisplayTrees(ctx, true)
	var blocks []*displaymodel.IssueTreeNode
	for i := range children {
		for j := range children[i].Rows {
			node := &children[i].Rows[j].Node
			if node.Text == "" {
				continue
			}
			if node.Document != nil {
				blocks = append(blocks, node)
				continue
			}
			reader.textIn(texttrees.ModeOfKind(node.Kind), &node.TextTree, node.Text)
		}
	}
	if err := s.blockTrees(ctx, reader, blocks); err != nil {
		return nil, err
	}
	reader.resolve()
	return children, nil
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
	outermost, err := refs.OutermostContainers(ctx, s.query, nested)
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
		_, stored, _, err := versions.Newest(ctx, s.query, artifactID)
		if err != nil {
			return fmt.Errorf("read a tree block's document: %w", err)
		}
		if err := stored.Admit(); err != nil {
			return err
		}
		parse := footnoteParseOf(stored.Text, artifactID, true)
		if called == nil {
			called = map[int]blockTreeSource{}
		}
		for index, source := range footnotesCalledIn(parse, drawn[artifactID]) {
			called[index] = source
		}
		for index, text := range drawn[artifactID] {
			if !text.ambiguous && !text.unplaced {
				continue
			}
			if prefix, found := rangedPrefix(stored.Text, parse.Nested, text.text); found {
				placements[index].prefix = prefix
			}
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
