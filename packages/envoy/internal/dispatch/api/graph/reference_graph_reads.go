package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"time"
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
				Block: edge.Block, CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq, at: edge.At,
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

type blockPinRead struct {
	model.BlockPin
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

type GraphNodeRead struct {
	model.GraphNode
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Pin      *blockPinRead            `json:"pin,omitempty"`
}

func (n *GraphNodeRead) Shape(reader *texttrees.Reader, footnotes graphkit.GraphFootnotes, prefixes graphkit.GraphPrefixes) {
	n.Pin = nil
	if pin := n.GraphNode.Pin; pin != nil {
		n.Pin = &blockPinRead{BlockPin: *pin}
		graphkit.RegisterGraphText(reader, n.GraphNode, "", &n.Pin.TextTree, core.WithoutPrefix(pin.Text, prefixes.Pin), footnotes.Pin)
	}
	graphkit.RegisterGraphText(reader, n.GraphNode, "", &n.TextTree, core.WithoutPrefix(n.GraphNode.Text, prefixes.Node), footnotes.Node)
	if reader != nil {
		n.GraphNode.Frames = framesWithAnswerTree(n.GraphNode.Frames)
	}
}

type GraphEdgeRead struct {
	Kind           string                     `json:"kind"`
	DependencyKind string                     `json:"dependency_kind,omitempty" enum:"build,runtime"`
	Direction      string                     `json:"direction"`
	Node           model.GraphNode            `json:"node"`
	Block          *model.GraphNode           `json:"block,omitempty"`
	Excerpt        *graphkit.GraphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt      time.Time                  `json:"created_at"`
	SourceSeq      *int64                     `json:"source_seq"`
	at             *model.GraphNode
}

type GraphReferencesRead struct {
	Node         GraphNodeRead   `json:"node"`
	Edges        []GraphEdgeRead `json:"edges"`
	UnknownKinds []string        `json:"unknown_kinds,omitempty"`
}
