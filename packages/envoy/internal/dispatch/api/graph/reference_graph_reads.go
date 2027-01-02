package graph

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func graphEdgeReads(edges []refs.Edge, trees bool, excerpts map[int]core.BlockTreeSource, hidden map[int][]int) []GraphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]GraphEdgeRead, len(edges))
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range edges {
			edge, read := &edges[index], &reads[index]
			*read = GraphEdgeRead{
				Kind: edge.Kind, DependencyKind: edge.DependencyKind, Direction: edge.Direction, Node: edge.Node,
				Block: edge.Block, CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq, At: edge.At,
			}
			if edge.Excerpt == nil {
				continue
			}
			read.Excerpt = &graphkit.GraphExcerptRead{GraphExcerpt: *edge.Excerpt}
			if left := hidden[index]; reader != nil && len(left) > 0 {
				read.Excerpt.TextTree = excerptTreeWithout(graphkit.GraphTextMode(edge.Node), edge.Excerpt.Text,
					graphkit.GraphTextPiece(edge.Node, edge.Excerpt.BlockID), excerpts[index], left)
				continue
			}
			graphkit.RegisterGraphText(reader, edge.Node, edge.Excerpt.BlockID, &read.Excerpt.TextTree, edge.Excerpt.Text, excerpts[index])
		}
	})
	return reads
}

type (
	GraphNodeRead = displaymodel.GraphNodeRead
	GraphEdgeRead = displaymodel.GraphEdgeRead
)

func graphNodeRead(reader *texttrees.Reader, node model.GraphNode, footnotes graphkit.GraphFootnotes, prefixes graphkit.GraphPrefixes) *GraphNodeRead {
	read := &GraphNodeRead{GraphNode: node}
	if pin := node.Pin; pin != nil {
		read.Pin = &displaymodel.BlockPinRead{BlockPin: *pin}
		graphkit.RegisterGraphText(reader, node, "", &read.Pin.TextTree, core.WithoutPrefix(pin.Text, prefixes.Pin), footnotes.Pin)
	}
	graphkit.RegisterGraphText(reader, node, "", &read.TextTree, core.WithoutPrefix(node.Text, prefixes.Node), footnotes.Node)
	if reader != nil {
		read.Frames = framesWithAnswerTree(read.Frames)
	}
	return read
}

type GraphReferencesRead struct {
	Node         GraphNodeRead   `json:"node"`
	Edges        []GraphEdgeRead `json:"edges"`
	UnknownKinds []string        `json:"unknown_kinds,omitempty"`
}
