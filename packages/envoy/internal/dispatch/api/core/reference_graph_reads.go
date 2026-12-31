package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type blockPinRead struct {
	model.BlockPin
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

type GraphNodeRead struct {
	model.GraphNode
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Pin      *blockPinRead            `json:"pin,omitempty"`
}

func (n *GraphNodeRead) Shape(reader *texttrees.Reader, footnotes graphFootnotes, prefixes graphPrefixes) {
	n.Pin = nil
	if pin := n.GraphNode.Pin; pin != nil {
		n.Pin = &blockPinRead{BlockPin: *pin}
		RegisterGraphText(reader, n.GraphNode, "", &n.Pin.TextTree, withoutPrefix(pin.Text, prefixes.pin), footnotes.pin)
	}
	RegisterGraphText(reader, n.GraphNode, "", &n.TextTree, withoutPrefix(n.GraphNode.Text, prefixes.node), footnotes.node)
	if reader != nil {
		n.GraphNode.Frames = framesWithAnswerTree(n.GraphNode.Frames)
	}
}

func GraphTextMode(node model.GraphNode) pmdoc.DisplayMode {
	kind := node.Kind
	if kind == "block" && node.Parent != nil {
		kind = node.Parent.Kind
	}
	return texttrees.ModeOfKind(kind)
}

func RegisterGraphText(reader *texttrees.Reader, node model.GraphNode, blockID string, field *displaymodel.DisplayTree, markdown string, source BlockTreeSource) {
	source.piece = GraphTextPiece(node, blockID)
	RegisterBlockTree(reader, GraphTextMode(node), field, markdown, source)
}

func GraphTextPiece(node model.GraphNode, blockID string) bool {
	_, ofDocument := refs.GraphDocumentBlock(node, blockID)
	return ofDocument || node.Kind == "block" && node.Parent != nil && refs.ItemBodyBlock(refs.ItemKind(node.Parent.Kind))
}

type ArtifactReferencesRead struct {
	Outgoing     []model.OutgoingReference           `json:"outgoing"`
	ReferencedBy []displaymodel.ReferencedByWithTree `json:"referenced_by"`
}

type GraphExcerptRead struct {
	model.GraphExcerpt
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

type GraphEdgeRead struct {
	Kind           string            `json:"kind"`
	DependencyKind string            `json:"dependency_kind,omitempty" enum:"build,runtime"`
	Direction      string            `json:"direction"`
	Node           model.GraphNode   `json:"node"`
	Block          *model.GraphNode  `json:"block,omitempty"`
	Excerpt        *GraphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	SourceSeq      *int64            `json:"source_seq"`
}

type GraphReferencesRead struct {
	Node         GraphNodeRead   `json:"node"`
	Edges        []GraphEdgeRead `json:"edges"`
	UnknownKinds []string        `json:"unknown_kinds,omitempty"`
}

type ReferenceLinkRead struct {
	Node     model.GraphNode          `json:"node"`
	Name     string                   `json:"name"`
	Kinds    []string                 `json:"kinds"`
	Via      model.ReferenceVia       `json:"via"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

type IssueReferencesRead struct {
	Members    []model.ReferenceMember `json:"members"`
	Truncated  bool                    `json:"truncated"`
	Links      []ReferenceLinkRead     `json:"links"`
	LinkedFrom []ReferenceLinkRead     `json:"linked_from"`
}
