package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func shapeItemBlocks(blocks *displaymodel.ItemBlocks, reader *core.DisplayTreeReader) {
	mode := core.GraphTextMode(blocks.Item)
	for index := range blocks.Blocks {
		reader.TextIn(mode, &blocks.Blocks[index].TextTree, pmdoc.PieceMarkdown(blocks.Blocks[index].Text))
	}
}

func (s *server) withItemBlockTrees(r *http.Request, blocks *displaymodel.ItemBlocks) {
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	shapeItemBlocks(blocks, reader)
	reader.Resolve()
}

func registerBacklinkExcerpts(ctx context.Context, rows []displaymodel.ReferencedByWithTree, trees bool) {
	core.ShapeBuilt(ctx, trees, func(reader *core.DisplayTreeReader) {
		for index := range rows {
			reader.TextIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}

func graphEdgeReads(ctx context.Context, edges []refs.Edge, trees bool, excerpts map[int]core.BlockTreeSource, hidden map[int][]int) []core.GraphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]core.GraphEdgeRead, len(edges))
	core.ShapeBuilt(ctx, trees, func(reader *core.DisplayTreeReader) {
		for index := range edges {
			edge, read := &edges[index], &reads[index]
			*read = core.GraphEdgeRead{
				Kind: edge.Kind, DependencyKind: edge.DependencyKind, Direction: edge.Direction, Node: edge.Node,
				Block: edge.Block, CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq,
			}
			if edge.Excerpt == nil {
				continue
			}
			read.Excerpt = &core.GraphExcerptRead{GraphExcerpt: *edge.Excerpt}
			if left := hidden[index]; reader != nil && len(left) > 0 {
				read.Excerpt.TextTree = excerptTreeWithout(core.GraphTextMode(edge.Node), edge.Excerpt.Text,
					core.GraphTextPiece(edge.Node, edge.Excerpt.BlockID), excerpts[index], left)
				continue
			}
			core.RegisterGraphText(reader, edge.Node, edge.Excerpt.BlockID, &read.Excerpt.TextTree, edge.Excerpt.Text, excerpts[index])
		}
	})
	return reads
}

func newIssueReferencesRead(ctx context.Context, references model.IssueReferences, trees bool) core.IssueReferencesRead {
	read := core.IssueReferencesRead{Members: references.Members, Truncated: references.Truncated}
	core.ShapeBuilt(ctx, trees, func(reader *core.DisplayTreeReader) {
		read.Links = referenceLinkReads(references.Links, reader)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, reader)
	})
	return read
}

func referenceLinkReads(rows []model.ReferenceLink, reader *core.DisplayTreeReader) []core.ReferenceLinkRead {
	if rows == nil {
		return nil
	}
	reads := make([]core.ReferenceLinkRead, len(rows))
	for index, row := range rows {
		reads[index] = core.ReferenceLinkRead{Node: row.Node, Name: row.Name, Kinds: row.Kinds, Via: row.Via}
		core.RegisterGraphText(reader, row.Node, "", &reads[index].NameTree, row.Name, core.BlockTreeSource{})
	}
	return reads
}
