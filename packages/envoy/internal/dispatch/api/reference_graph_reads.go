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

// The reference graph's read shapes: the nodes, edges, excerpts and links the graph reads answer,
// the blocks of a comment or a message, and the items a document cites and is cited by, each
// carrying the display tree of its text for a caller that sent `Dispatch-Trees: 1`
// (display_trees.go holds the reader they register with).

// blockPinRead is a block reference pinned to a version, with the tree of the text that version
// held.
type blockPinRead struct {
	model.BlockPin
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

// graphNodeRead is one end of a reference-graph edge as the dashboard reads it: the node, the
// tree of its own text, and the pin carrying the tree of the text it recorded. A reference's
// title is read from one of those trees, as an ask's and a comment's titles are read from theirs.
type graphNodeRead struct {
	model.GraphNode
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Pin      *blockPinRead            `json:"pin,omitempty"`
}

// shape rebuilds the shadowing pin from the node and registers both texts with the request's
// reader, each with the footnotes it calls that its document defines outside it where the node is
// a document's block (graphFootnotes, registerGraphText). Such a node's text and its pin's are the
// block's stored texts, whose lines after the first carry the prefix of the block's containers, a
// list item's indentation or a quote's `>`: each is registered with its prefix in prefixes taken
// off (withoutPrefix), which its read learned from the blocks holding the block
// (readGraphPrefixes), the node's from those the block stands in now and the pin's from those it
// stood in at the pinned version, so the tree is the one the block's document draws for it, or,
// where the read does not learn those blocks, from a typed block's closing fence, as the coverage
// and the results reads learn it (documentBlockPrefix). A block whose bytes stand at two or more
// starts that container syntax allows in its outermost container's text, where two of those starts
// write different prefixes, a block whose placement in that text passed what the request had left
// of placementWorkMax (containerIndex.place), and a pin at a version older than the graph store's
// parent tuples, which state none of the blocks that held it then, have their prefix from their
// document's parse instead, where the request reads that document (readGraphFootnotes). The
// footnotes are read from the texts as stored, which call the same labels. Every other node's
// prefixes are empty (readGraphPrefixes), and withoutPrefix answers a text with no prefix as it
// stands, so its texts are registered as they stand. Both texts are read in the node's mode
// (graphTextMode), a text of a block of a document, a comment or a message as the piece it is and
// every other text, such as a part of an ask or a run's words, as a whole text (registerGraphText).
func (n *graphNodeRead) shape(reader *displayTreeReader, footnotes graphFootnotes, prefixes graphPrefixes) {
	n.Pin = nil
	if pin := n.GraphNode.Pin; pin != nil {
		n.Pin = &blockPinRead{BlockPin: *pin}
		registerGraphText(reader, n.GraphNode, "", &n.Pin.TextTree, withoutPrefix(pin.Text, prefixes.pin), footnotes.pin)
	}
	registerGraphText(reader, n.GraphNode, "", &n.TextTree, withoutPrefix(n.GraphNode.Text, prefixes.node), footnotes.node)
}

// graphTextMode is the display mode the texts of node that a read of the reference graph draws are
// read in - its own text, its pin's, an edge's excerpt of it and the name an issue's references row
// gives it: the mode of the node's kind, and for a block the mode of the node holding it, its
// parent (texttrees.ModeOfKind).
func graphTextMode(node model.GraphNode) pmdoc.DisplayMode {
	kind := node.Kind
	if kind == "block" && node.Parent != nil {
		kind = node.Parent.Kind
	}
	return texttrees.ModeOfKind(kind)
}

// registerGraphText registers with reader, as field, the tree of markdown, a text of node that a
// read of the graph draws - its own text, its pin's, the excerpt of it cut at the block blockID,
// or its name - read in node's mode (graphTextMode) with source beside it (registerBlockTree),
// a piece where graphTextPiece says it is one.
func registerGraphText(reader *displayTreeReader, node model.GraphNode, blockID string, field *displaymodel.DisplayTree, markdown string, source blockTreeSource) {
	source.piece = graphTextPiece(node, blockID)
	registerBlockTree(reader, graphTextMode(node), field, markdown, source)
}

// graphTextPiece is whether a text of node that a read of the graph draws, cut at the block
// blockID, is cut from inside a whole text, a piece (blockTreeSource.piece): a text of a
// document's block (graphDocumentBlock), cut from its document's markdown, and of a block of a
// comment's or a message's body (itemBodyBlock), whose parent is that item. Every other text such
// a read draws is a whole text read from its start, whose leading U+FEFF is the byte order mark a
// read drops: a part of an ask, a finding of a lens, a run's words, the head of an item's text
// and a name.
func graphTextPiece(node model.GraphNode, blockID string) bool {
	_, ofDocument := graphDocumentBlock(node, blockID)
	return ofDocument || node.Kind == "block" && node.Parent != nil && itemBodyBlock(refs.ItemKind(node.Parent.Kind))
}

// shapeItemBlocks registers with reader the tree of each block's text of blocks. Each block's
// text is a piece of a comment's or a message's body, so it is read in that item's own mode
// (graphTextMode), the body mode: a block holding the `<!-- legion: … -->` footer an agent
// appends draws as the body it was cut from draws it, which is as nothing. It is read as a piece
// (pmdoc.PieceMarkdown), as newReplyBlockRead reads the excerpt of such a block: a U+FEFF it
// starts with is text inside the body, not the byte order mark a whole text's read drops. The
// caller hands over the blocks its answer carries, because the reader fills the field it was
// given and not a copy of it (displayTreeReader.text).
func shapeItemBlocks(blocks *displaymodel.ItemBlocks, reader *displayTreeReader) {
	mode := graphTextMode(blocks.Item)
	for index := range blocks.Blocks {
		reader.textIn(mode, &blocks.Blocks[index].TextTree, pmdoc.PieceMarkdown(blocks.Blocks[index].Text))
	}
}

// withItemBlockTrees gives each of blocks' blocks the tree of its text, for a request that sent
// `Dispatch-Trees: 1` and for no other: the request's reader, the blocks registered with it
// (shapeItemBlocks), and the reader resolved.
func (s *server) withItemBlockTrees(r *http.Request, blocks *displaymodel.ItemBlocks) {
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	shapeItemBlocks(blocks, reader)
	reader.resolve()
}

// outgoingReferenceRead is one item a document cites as the dashboard reads it: the edge, with
// the cited document carrying the tree of its approval's reason. It declares
// model.OutgoingReference's fields in that row's own order, as graphEdgeRead declares the
// edge's, so an answer without the trees header is the bytes model.OutgoingReference writes.
type outgoingReferenceRead struct {
	Kind     string        `json:"kind"`
	ToID     string        `json:"to_id"`
	Artifact *artifactRead `json:"artifact,omitempty"`
}

// artifactReferencesRead is what GET /api/v1/artifacts/{id}/references answers: the items the
// document cites, each cited document carrying the tree of its approval's reason, and the items
// that cite it, each carrying the tree of its excerpt (displaymodel.ReferencedByWithTree).
type artifactReferencesRead struct {
	Outgoing     []outgoingReferenceRead             `json:"outgoing"`
	ReferencedBy []displaymodel.ReferencedByWithTree `json:"referenced_by"`
}

// outgoingReferenceReads is the cited items shaped for the dashboard, each cited document's
// approval reason registered with the request's reader: the reason is a stored text, whose tree
// the review that wrote it stored.
func outgoingReferenceReads(outgoing []model.OutgoingReference, reader *displayTreeReader) []outgoingReferenceRead {
	reads := make([]outgoingReferenceRead, len(outgoing))
	for index := range outgoing {
		edge := &outgoing[index]
		reads[index] = outgoingReferenceRead{Kind: edge.Kind, ToID: edge.ToID}
		if edge.Artifact == nil {
			continue
		}
		reads[index].Artifact = &artifactRead{Artifact: *edge.Artifact}
		reads[index].Artifact.shape(reader)
	}
	return reads
}

// registerBacklinkExcerpts registers each backlink's excerpt with reader. An excerpt is a cut of
// a stored text - the head of the citing item's text or of the block holding the mention
// (refs.ReferencedBy) - which no writer stores a tree of, so it is read where it stands
// (shapeBuilt) and stored nowhere, as an edge's excerpt is (graphEdgeReads). Each is read in the
// mode of the item it was cut from, the kind the row itself names (texttrees.ModeOfKind), so the
// head of a comment that ends in an agent's footer draws as that comment draws it.
func registerBacklinkExcerpts(rows []displaymodel.ReferencedByWithTree, trees bool) {
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range rows {
			reader.textIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}

// graphExcerptRead is the excerpt an edge shows, with the tree of its text. Every excerpt that
// has a text carries one, a name's as well as a body's head: the head of a block, of an ask, a
// comment or a message, or a document's mention at the block holding it, is drawn through the
// renderer from this tree, and an issue's title, a document's name and a component's title
// (refs.Edges) are drawn as the characters they are, so their tree is sent and never read. One
// rule for every excerpt keeps the answer's own promise that a text with a `_tree` beside it
// always has it, which the dashboard's recordings hold every answer to.
type graphExcerptRead struct {
	model.GraphExcerpt
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

// graphEdgeRead is one edge of a reference-graph read as the dashboard reads it: the edge, with
// its excerpt carrying the tree of the excerpt's text. It declares model.GraphEdge's fields in
// the edge's own order rather than embedding the edge and shadowing its excerpt, which would
// write `excerpt` after `created_at` and `source_seq` for every caller (the read shapes above):
// so an answer without the trees header is the bytes model.GraphEdge writes, and one with it
// differs only by the `text_tree` inside each excerpt.
type graphEdgeRead struct {
	Kind      string            `json:"kind"`
	Direction string            `json:"direction"`
	Node      model.GraphNode   `json:"node"`
	Block     *model.GraphNode  `json:"block,omitempty"`
	Excerpt   *graphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	SourceSeq *int64            `json:"source_seq"`
}

// graphEdgeReads is a read's edges shaped for the dashboard, an absent list staying absent, each
// excerpt's tree read where it stands for a caller that asked for the trees (shapeBuilt). An
// excerpt is a cut - the head of a block's or a node's text (refs.BlockExcerpt, refs.Edges) - or
// a name, which no writer stores a tree of: registered with the request's reader it would be
// asked of the table and stored there, one row for every distinct excerpt that no reader of a
// stored text ever takes. An excerpt of a document's block is read with the footnotes it calls
// that its document defines outside the block, its source in excerpts under the edge's index
// (graphFootnotes, registerBlockTree). Being a cut, such an excerpt can stop inside a block whose
// end the cut leaves out, a fenced code block among them, which then holds the stand-in
// definitions read after it: that excerpt keeps the tree of its text alone (registerBlockTree),
// so every excerpt with a text carries a tree (graphExcerptRead). Each excerpt is read in the mode
// of the node it was cut from, the edge's node (graphTextMode): one cut from a document's block
// or from a block of a comment's or a message's body as a piece, and the head of a node's own
// text and a name as the whole text it starts (registerGraphText). An excerpt whose index hidden
// names leaves out of its tree the task-form comments at the Starts it lists
// (graph_excerpt_comments.go): its tree is read where it stands, a piece spelled as one, with
// those nodes taken out (excerptTreeWithout), and its text keeps every byte.
func graphEdgeReads(edges []refs.Edge, trees bool, excerpts map[int]blockTreeSource, hidden map[int][]int) []graphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]graphEdgeRead, len(edges))
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range edges {
			edge, read := &edges[index], &reads[index]
			*read = graphEdgeRead{
				Kind: edge.Kind, Direction: edge.Direction, Node: edge.Node, Block: edge.Block,
				CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq,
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

// graphReferencesRead is what GET /api/v1/references answers, and the read GET /api/v2/references
// pages (readReferences, referencesV2): the queried node and every edge shaped to carry their
// trees.
type graphReferencesRead struct {
	Node  graphNodeRead   `json:"node"`
	Edges []graphEdgeRead `json:"edges"`
	// UnknownKinds is model.GraphReferences' own member, kept here because this shape answers
	// that route now: the edge kinds this build does not know, which a newer build wrote while
	// two builds serve one database.
	UnknownKinds []string `json:"unknown_kinds,omitempty"`
}

// referenceLinkRead is one row of an issue's references read as the dashboard reads it: the row,
// with the tree of its name. It declares model.ReferenceLink's fields in the row's own order, as
// graphEdgeRead declares the edge's, and the tree after them, so an answer without the trees
// header is the bytes model.ReferenceLink writes, and one with it differs only by the `name_tree`
// that closes each row.
type referenceLinkRead struct {
	Node     model.GraphNode          `json:"node"`
	Name     string                   `json:"name"`
	Kinds    []string                 `json:"kinds"`
	Via      model.ReferenceVia       `json:"via"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

// referenceMemberRead is one document of an issue's references read as the dashboard reads it:
// the row, with the document carrying the tree of its approval's reason. It declares
// model.ReferenceMember's fields in the row's own order, as referenceLinkRead declares the
// link's.
type referenceMemberRead struct {
	Artifact artifactRead       `json:"artifact"`
	Kind     string             `json:"kind,omitempty" enum:"artifact,lens"`
	Address  string             `json:"address,omitempty"`
	Depth    int                `json:"depth"`
	Via      model.ReferenceVia `json:"via"`
}

// issueReferencesRead is what GET /api/v1/issues/{key}/references answers: model.IssueReferences'
// fields in its own order, each member's document carrying the tree of its approval's reason and
// each row of links and linked_from the tree of its name.
type issueReferencesRead struct {
	Members    []referenceMemberRead `json:"members"`
	Truncated  bool                  `json:"truncated"`
	Links      []referenceLinkRead   `json:"links"`
	LinkedFrom []referenceLinkRead   `json:"linked_from"`
}

// referenceMemberReads is the members shaped to carry each document's approval reason, an absent
// list staying absent. The list is made whole before any reason is registered, since each tree
// field must stand where it will still stand when reader resolves.
func referenceMemberReads(members []model.ReferenceMember, reader *displayTreeReader) []referenceMemberRead {
	if members == nil {
		return nil
	}
	reads := make([]referenceMemberRead, len(members))
	for index := range members {
		reads[index] = referenceMemberRead{
			Artifact: artifactRead{Artifact: members[index].Artifact},
			Kind:     members[index].Kind,
			Address:  members[index].Address,
			Depth:    members[index].Depth,
			Via:      members[index].Via,
		}
	}
	for index := range reads {
		reads[index].Artifact.shape(reader)
	}
	return reads
}

// newIssueReferencesRead is an issue's references read shaped for the dashboard. Each row's name
// is read into its tree where it stands for a caller that asked for the trees (shapeBuilt): a
// name is the words the graph read shows for the far node (refs.Closure) - a document's name, an
// issue's title, or the head of an item's text - a cut no writer stores a tree of, so it is read
// as graphEdgeReads reads an excerpt, in the mode of its node, and stored nowhere. Each member's
// approval reason is a stored text instead, whose tree the review that wrote it stored, so it
// goes through the request's own reader.
func newIssueReferencesRead(references model.IssueReferences, reader *displayTreeReader, trees bool) issueReferencesRead {
	read := issueReferencesRead{Members: referenceMemberReads(references.Members, reader), Truncated: references.Truncated}
	shapeBuilt(trees, func(built *displayTreeReader) {
		read.Links = referenceLinkReads(references.Links, built)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, built)
	})
	return read
}

// referenceLinkReads is rows shaped to carry each name's tree, an absent list staying absent and
// an empty one empty. A block's name is its excerpt, a piece of the text the block is cut from
// where the block is a document's, a comment's or a message's, and every other name is read as
// the whole text it is (registerGraphText). The list is made whole before any name is
// registered, since each tree field must stand where it will still stand when reader resolves.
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
