package graph

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func graphEdgeReads(ctx context.Context, edges []refs.Edge, trees bool, excerpts map[int]core.BlockTreeSource, hidden map[int][]int) []core.GraphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]core.GraphEdgeRead, len(edges))
	texttrees.ShapeBuilt(ctx, trees, func(reader *texttrees.Reader) {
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
