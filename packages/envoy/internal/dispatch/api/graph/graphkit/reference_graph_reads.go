package graphkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func GraphTextMode(node model.GraphNode) pmdoc.DisplayMode {
	kind := node.Kind
	if kind == "block" && node.Parent != nil {
		kind = node.Parent.Kind
	}
	return texttrees.ModeOfKind(kind)
}

func RegisterGraphText(reader *texttrees.Reader, node model.GraphNode, blockID string, field *displaymodel.DisplayTree, markdown string, source core.BlockTreeSource) {
	source.Piece = GraphTextPiece(node, blockID)
	core.RegisterBlockTree(reader, GraphTextMode(node), field, markdown, source)
}

func GraphTextPiece(node model.GraphNode, blockID string) bool {
	_, ofDocument := refs.GraphDocumentBlock(node, blockID)
	return ofDocument || node.Kind == "block" && node.Parent != nil && refs.ItemBodyBlock(refs.ItemKind(node.Parent.Kind))
}

type GraphExcerptRead struct {
	model.GraphExcerpt
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}
