package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type blockPinRead struct {
	model.BlockPin
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

type graphNodeRead struct {
	model.GraphNode
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Pin      *blockPinRead            `json:"pin,omitempty"`
}

func (n *graphNodeRead) shape(reader *displayTreeReader, footnotes graphFootnotes, prefixes graphPrefixes) {
	n.Pin = nil
	if pin := n.GraphNode.Pin; pin != nil {
		n.Pin = &blockPinRead{BlockPin: *pin}
		registerGraphText(reader, n.GraphNode, "", &n.Pin.TextTree, withoutPrefix(pin.Text, prefixes.pin), footnotes.pin)
	}
	registerGraphText(reader, n.GraphNode, "", &n.TextTree, withoutPrefix(n.GraphNode.Text, prefixes.node), footnotes.node)
}

func graphTextMode(node model.GraphNode) pmdoc.DisplayMode {
	kind := node.Kind
	if kind == "block" && node.Parent != nil {
		kind = node.Parent.Kind
	}
	return texttrees.ModeOfKind(kind)
}

func registerGraphText(reader *displayTreeReader, node model.GraphNode, blockID string, field *displaymodel.DisplayTree, markdown string, source blockTreeSource) {
	source.piece = graphTextPiece(node, blockID)
	registerBlockTree(reader, graphTextMode(node), field, markdown, source)
}

func graphTextPiece(node model.GraphNode, blockID string) bool {
	_, ofDocument := graphDocumentBlock(node, blockID)
	return ofDocument || node.Kind == "block" && node.Parent != nil && itemBodyBlock(refs.ItemKind(node.Parent.Kind))
}

func shapeItemBlocks(blocks *displaymodel.ItemBlocks, reader *displayTreeReader) {
	mode := graphTextMode(blocks.Item)
	for index := range blocks.Blocks {
		reader.textIn(mode, &blocks.Blocks[index].TextTree, pmdoc.PieceMarkdown(blocks.Blocks[index].Text))
	}
}

func (s *server) withItemBlockTrees(r *http.Request, blocks *displaymodel.ItemBlocks) {
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	shapeItemBlocks(blocks, reader)
	reader.resolve()
}

type artifactReferencesRead struct {
	Outgoing     []model.OutgoingReference           `json:"outgoing"`
	ReferencedBy []displaymodel.ReferencedByWithTree `json:"referenced_by"`
}

func registerBacklinkExcerpts(rows []displaymodel.ReferencedByWithTree, trees bool) {
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range rows {
			reader.textIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}

type graphExcerptRead struct {
	model.GraphExcerpt
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

type graphEdgeRead struct {
	Kind           string            `json:"kind"`
	DependencyKind string            `json:"dependency_kind,omitempty" enum:"build,runtime"`
	Direction      string            `json:"direction"`
	Node           model.GraphNode   `json:"node"`
	Block          *model.GraphNode  `json:"block,omitempty"`
	Excerpt        *graphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	SourceSeq      *int64            `json:"source_seq"`
}

func graphEdgeReads(edges []refs.Edge, trees bool, excerpts map[int]blockTreeSource, hidden map[int][]int) []graphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]graphEdgeRead, len(edges))
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range edges {
			edge, read := &edges[index], &reads[index]
			*read = graphEdgeRead{
				Kind: edge.Kind, DependencyKind: edge.DependencyKind, Direction: edge.Direction, Node: edge.Node,
				Block: edge.Block, CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq,
			}
			if edge.Excerpt == nil {
				continue
			}
			read.Excerpt = &graphExcerptRead{GraphExcerpt: *edge.Excerpt}
			if left := hidden[index]; reader != nil && len(left) > 0 {
				read.Excerpt.TextTree = excerptTreeWithout(graphTextMode(edge.Node), edge.Excerpt.Text,
					graphTextPiece(edge.Node, edge.Excerpt.BlockID), excerpts[index], left)
				continue
			}
			registerGraphText(reader, edge.Node, edge.Excerpt.BlockID, &read.Excerpt.TextTree, edge.Excerpt.Text, excerpts[index])
		}
	})
	return reads
}

type graphReferencesRead struct {
	Node         graphNodeRead   `json:"node"`
	Edges        []graphEdgeRead `json:"edges"`
	UnknownKinds []string        `json:"unknown_kinds,omitempty"`
}

type referenceLinkRead struct {
	Node     model.GraphNode          `json:"node"`
	Name     string                   `json:"name"`
	Kinds    []string                 `json:"kinds"`
	Via      model.ReferenceVia       `json:"via"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

type issueReferenceGraphRead struct {
	Node     model.GraphNode `json:"node"`
	Incoming []graphEdgeRead `json:"incoming"`
	Outgoing []graphEdgeRead `json:"outgoing"`
}

type issueReferencesRead struct {
	Members    []model.ReferenceMember  `json:"members"`
	Truncated  bool                     `json:"truncated"`
	Links      []referenceLinkRead      `json:"links"`
	LinkedFrom []referenceLinkRead      `json:"linked_from"`
	Graph      *issueReferenceGraphRead `json:"graph,omitempty"`
}

func newIssueReferencesRead(references model.IssueReferences, trees bool) issueReferencesRead {
	read := issueReferencesRead{Members: references.Members, Truncated: references.Truncated}
	shapeBuilt(trees, func(reader *displayTreeReader) {
		read.Links = referenceLinkReads(references.Links, reader)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, reader)
	})
	return read
}

func referenceLinkReads(rows []model.ReferenceLink, reader *displayTreeReader) []referenceLinkRead {
	if rows == nil {
		return nil
	}
	reads := make([]referenceLinkRead, len(rows))
	for index, row := range rows {
		reads[index] = referenceLinkRead{Node: row.Node, Name: row.Name, Kinds: row.Kinds, Via: row.Via}
		registerGraphText(reader, row.Node, "", &reads[index].NameTree, row.Name, blockTreeSource{})
	}
	return reads
}
