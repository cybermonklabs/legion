package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// queueAskParts is docs.Ledger.QueueAskParts bound to this server's URL: the parts of the ask
// this write just wrote - its question, its options and its answer - planned in the read phase
// and queued in the transaction's write phase, written at `at`, with what they moved merged
// into beside, the counted changes the same write already holds, so the event it appends names
// them all. The parts are read with the whole grammar, through a reader of their own
// (refs.NewReaderInScope), which the ledger builds. document is the one the parts' `#id`s
// resolve against for an ask whose insert this transaction has queued
// (refs.PendingAskDocument), nil for an ask already stored, whose row ScopeOf reads.
// questionReconciled says the write queued the reconciliation of the ask's question before the
// parts (queueNewAskReferences, queueEditedReferences); a write that holds the parts alone - an
// answer, a resolution, a restoration - passes false, and the parts' step reconciles the question
// too and settles the ask's row of the forms queue after both (docs.Ledger.QueueAskParts).
func (s *server) queueAskParts(
	ctx context.Context,
	ledger *docs.Ledger,
	ask model.Ask,
	document *refs.PendingDocument,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, error) {
	return ledger.QueueAskParts(ctx, ask, s.deps.Origins, document, at, questionReconciled, beside)
}

// referencesSinceWait bounds how long a since read waits for the safe horizon to pass every event
// committed before the read (events.Horizon.Await). Only an event write of Dispatch's own database
// held open that long keeps the horizon back that long: the horizon waits on no other
// transaction. A poller would rather have the mentions at or below the horizon now, and the rest
// on its next read, than an answer that waits on another event write for as long as it stays open.
const referencesSinceWait = time.Second

// getReferences reads one node's edges in the reference graph: ?to= lists every edge pointing
// at the node (backlinks), ?from= every edge it writes; exactly one is required. ?kind= narrows
// edge types and ?since= keeps mentions introduced after an events.id, which excludes
// structural edges. Cross-project by design: no project filter. A block reference names a
// block node carrying its whole current text; one pinned to a version of its document, or a
// revision of its ask's parts or of its comment, also reads the block as that version or revision
// recorded it (blockReferenceNode, itemBlockReferenceNode). A finding of a lens
// (`dispatch://lens/<uuid>#b-<id>`) is the registry's lens_block node, read as a lens, a risk or a
// constraint is (refs.Node). A document's address that moved to a lens - the pre-mortem
// conversion retires a document and moves its address to the lens it writes in its place - answers
// that lens (movedDocumentNode), as a moved block's old address answers the block it moved to. A
// ?kind= this build does not emit - a newer build's, during a release - has no edges here, and the
// answer lists it in unknown_kinds rather than refusing the read. The edges, with the excerpts of
// their document mentions, are read with JIT off (inReferencesListRead); the node is read before
// them on the pool.
//
// A since read keeps only mentions whose event is at or below the safe horizon
// (events.Horizon), at or below which every event is final. A poller passes the highest
// source_seq it was shown as its next since, and event ids are not commit order: a mention whose
// event drew a lower id and committed after a higher one was read would otherwise fall below
// that since and never be shown. The read caps at the horizon sinceHorizon answers, which is at
// or above every event committed before the read unless an open transaction holds the horizon
// back past referencesSinceWait: so a since read answers every mention committed before it, the
// caller's own included, and one held back answers the mentions at or below the horizon and
// leaves the rest to a later read.
//
// A ?to= reference whose item id or block id is written short is read as the one item of the
// owner the reference names that carries it (wholeReference), so the node answered carries the
// whole id and the page behind it reads its record under that. The owner decides a prefix and
// nothing else: a whole id is read whatever owner the reference names, as this route has always
// read one (refs.loadAskNodes filters on the id alone). That asymmetry is deliberate. A whole id
// already names one row, so an owner that disagrees with it says nothing this read needs; a
// prefix names a row only within some set, and the set the reference itself names is the one
// its writer meant and the only one that can be answered without guessing.
func (s *server) getReferences(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query, ref, unknownKinds, err := parseReferencesQuery(r, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, ok := s.readReferences(w, r, actor, query, ref, unknownKinds, human)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// readReferences is the read of one node's edges both versions of the references route make once
// each has read its own query into query, ref and unknownKinds (parseReferencesQuery, and
// listReferencesV2's): the node, its edges and the document mention excerpts the caller may see.
// An unreadable document or block of one answers as missing before its contents are read. Item
// roots are checked against their actual file owner, and the list omits edges whose other end has
// an unreadable project or document. The caller's viewer is resolved once for the request whether
// or not the record exists (withRequestViewer, requestViewer). It writes a
// refusal itself and answers false, so each route writes only what it answers.
func (s *server) readReferences(
	w http.ResponseWriter, r *http.Request, caller model.Actor, query refs.Query, ref text.Ref, unknownKinds []string, human bool,
) (graphReferencesRead, bool) {
	r = requestWithViewer(r, caller)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	if address, namesDocument := documentAddressOf(ref); namesDocument {
		hidden, err := unreadReferenceFile(r.Context(), s.deps.Store.Pool, viewer,
			refs.ReferenceFileSource{Kind: "artifact", ID: address})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		if hidden {
			s.writeHandlerError(w, r, missingReferencedDocument(query, ref))
			return graphReferencesRead{}, false
		}
	}
	who := caller
	if query.Direction == "in" {
		resolved, ok := s.wholeReference(w, r, ref, who, human)
		if !ok {
			return graphReferencesRead{}, false
		}
		ref = resolved
		// The whole id of a prefix, under the same kind: parseReferencesQuery has already
		// refused every kind TargetOf stores nothing for, so this one names a node.
		target, _ := refs.TargetOf(ref)
		query.Kind, query.ID = target.Kind, target.ID
	}
	var node model.GraphNode
	// A finding of a lens is a block of no document and of no item: no version or revision of one
	// is on record and no reference pins one (text.ParseRef reads none), so it is read at its
	// address as any node of the registry is, through its own kind's predicate.
	if ref.Kind == "block" && query.Kind != graphstore.KindLensBlock {
		if ref.Item != "" {
			node, err = s.itemBlockReferenceNode(r.Context(), who, viewer, query, ref)
		} else {
			node, err = s.blockReferenceNode(r.Context(), who, query, ref)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		if node.Pin != nil && node.Pin.State == "removed" {
			// The graph lists no link to a block no current version holds.
			trees := wantsDisplayTrees(r)
			prefixes, err := s.readGraphPrefixes(r.Context(), node, trees)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			footnotes := s.readGraphFootnotes(r.Context(), node, nil, trees, &prefixes)
			reader := s.readDisplayTrees(r.Context(), trees)
			answer := graphReferencesRead{Node: graphNodeRead{GraphNode: node}, Edges: []graphEdgeRead{}, UnknownKinds: unknownKinds}
			answer.Node.shape(reader, footnotes, prefixes)
			reader.resolve()
			return answer, true
		}
	} else {
		if query.Direction == "out" && ref.Kind == "artifact" {
			if err := s.deps.Store.Pool.QueryRow(r.Context(), `select id::text from artifacts where ref_key = $1`, query.ID).Scan(&query.ID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					s.writeHandlerError(w, r, errorf(apicode.NotFound, "no document at %s", query.ID))
					return graphReferencesRead{}, false
				}
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
		}
		var found bool
		if query.Direction == "in" && ref.Kind == "artifact" {
			if node, found, err = s.movedDocumentNode(r.Context(), who, query.ID); err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
		}
		if !found {
			// A ?to= names its node itself, so a recorded result it names is read as one
			// (refs.WithResultNodes); a ?from= reads as a default read, which leaves results out.
			nodeCtx := r.Context()
			if query.Direction == "in" {
				nodeCtx = refs.WithResultNodes(nodeCtx)
			}
			node, found, err = refs.Node(nodeCtx, s.deps.Store.Pool, who, query.Kind, query.ID, query.Direction == "in")
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
		}
		if !found {
			s.writeHandlerError(w, r, errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID))
			return graphReferencesRead{}, false
		}
		if unreadProject(viewer, node.Project) {
			s.writeHandlerError(w, r, unreadNodeAnswer(query, ref))
			return graphReferencesRead{}, false
		}
		if node.Kind == "ask" || node.Kind == "comment" {
			hidden, err := unreadReferenceFile(r.Context(), s.deps.Store.Pool, viewer, referenceFileSource(node))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			if hidden {
				s.writeHandlerError(w, r, unreadNodeAnswer(query, ref))
				return graphReferencesRead{}, false
			}
		}
	}
	// When this build knows none of the kinds the caller named, no edge is of them; refs.Edges
	// with no Kinds would read every kind.
	readEdges := len(query.Kinds) > 0 || len(unknownKinds) == 0
	if readEdges && query.Since != nil {
		safe, err := s.sinceHorizon(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		query.Through = &safe
	}
	trees := wantsDisplayTrees(r)
	edges := []refs.Edge{}
	var listed graphEdgeList
	if readEdges {
		read, err := s.inReferencesListRead(r.Context(), who, viewer, query, trees)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		listed, edges = read, read.edges
	}
	// The node's own text and the text its pin recorded go through the request's reader; each
	// edge's excerpt is a cut, read where it stands (graphEdgeReads), without each task-form
	// comment its cut or the whole text it was cut from shows to be a task's empty paragraph,
	// which is decided here, once the list read's transaction is over (graphExcerptsHidden). The
	// node's text and its pin's are read with the prefix of the block's containers taken off
	// (readGraphPrefixes), and each text of a document's block with the footnotes it calls that its
	// document defines outside it (readGraphFootnotes). The prefixes are read first, from the block
	// index and the graph store's parent tuples, and that read reads no document. The read of the
	// footnotes then reads each document the request reads, within the request's bound of
	// documents, and sets the prefix of an ambiguous or an unplaced text from the parse of its
	// document, which it reads for the text's notes too.
	prefixes, err := s.readGraphPrefixes(r.Context(), node, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	footnotes := s.readGraphFootnotes(r.Context(), node, edges, trees, &prefixes)
	reader := s.readDisplayTrees(r.Context(), trees)
	answer := graphReferencesRead{
		Node:         graphNodeRead{GraphNode: node},
		Edges:        graphEdgeReads(edges, trees, footnotes.excerpts, s.graphExcerptsHidden(listed, trees)),
		UnknownKinds: unknownKinds,
	}
	answer.Node.shape(reader, footnotes, prefixes)
	reader.resolve()
	return answer, true
}

// missingReferencedDocument is what readReferences answers ref, a reference to a document or to a
// block of one, where no document stands at its address: the 404 of a document read by its
// backlinks, which names the node's kind, and the 404 of a document read by its links and of a
// block's document, which names the document (blockReferenceNode).
func missingReferencedDocument(query refs.Query, ref text.Ref) error {
	address, _ := documentAddressOf(ref)
	if ref.Kind == "artifact" && query.Direction == "in" {
		return errorf(apicode.NotFound, "no %s at %s", query.Kind, address)
	}
	return errorf(apicode.NotFound, "no document at %s", address)
}

// unreadNodeAnswer is what readReferences answers ref, a reference whose node belongs to a project
// the caller does not read: the 404 of the same reference to a node no row holds, the document's
// for a document (missingReferencedDocument), whose address a read by its links has swapped for
// its uuid by then, and for every other kind the 404 of a node refs.Node finds nothing for.
func unreadNodeAnswer(query refs.Query, ref text.Ref) error {
	if ref.Kind == "artifact" {
		return missingReferencedDocument(query, ref)
	}
	return errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID)
}

// graphNodeText is the key readGraphFootnotes reads the queried node's own text under, in the one
// call that reads it with each edge's excerpt under the edge's index, which is never negative.
const graphNodeText = -1

// graphFootnotes is, for a read of the reference graph, the source of the tree of each text of a
// document's block the read draws (blockTreeSource), the footnotes the text calls that its
// document defines outside the block. node is the queried node's own text and excerpts each
// edge's excerpt, by the edge's index, both read with the definitions of the document as it
// stands; pin is the text the node's pin recorded, read with the definitions of the version it
// pins. A text with no source, and every text of a node that is no document's block, is drawn
// from its text alone, and so is a text whose tree with the stand-ins cannot have them taken out,
// an excerpt cut inside a fenced code block among them (registerBlockTree).
type graphFootnotes struct {
	node, pin blockTreeSource
	excerpts  map[int]blockTreeSource
}

// readGraphFootnotes is the footnotes of the texts of documents' blocks that a read of the
// reference graph draws for a caller given trees (wantsDisplayTrees): node's own text and the
// text its pin recorded, where node is a document's block, and the excerpt of each of edges
// that is cut from one (graphDocumentBlock). An ask, a comment, a message and a block of one is
// no document's, and its texts read no footnotes. They are read by calledFootnotes as the batched
// reference read reads a block's stored text: the node's text and the excerpts in one call, so
// each document is read and parsed once however many of its blocks the read draws, and only
// where one of those texts holds a call at all (`[^`) or is ambiguous or unplaced. The pin's text
// is read in a call of its own, with the definitions of the version it pins: it is that version's
// text, whose calls that version's definitions resolve, and a reader of the pinned version reads
// the note that version gave, where the document as it stands may define another or none. A caller
// given no trees reads no document.
//
// prefixes is what the read of the node's containers answered (readGraphPrefixes), which this
// read completes. Where that read found the node's text or the pin's ambiguous, its bytes at two
// or more starts that container syntax allows in its outermost container's text, where two of
// those starts write different prefixes, or unplaced, its prefix left to its document's parse
// with no answer of its own from the read of its containers, because its placement passed what
// the request had left of placementWorkMax (containerIndex.place), or, for the pin's text at a
// version older than the graph store's parent tuples, because nothing records the block's
// containers at that version, the text's call reads its prefix from the parse of its document,
// with the ranges of its nested blocks, in the read and the parse that serve its notes: the
// node's text in the first call, at the latest version, and the pin's in the pin's call, at the
// version it pins, which is made for an ambiguous or an unplaced pin whose text calls no note
// too. The text's prefix in prefixes is then set to that of the first nested block of the parse
// whose bytes are the text (rangedPrefix), and stays the first start's for an ambiguous text,
// and the one of a text whose containers the block index does not record for an unplaced one,
// where the parse gives the text no range or its document is not read.
//
// The read reads at most footnoteDocumentsMax documents, as the batched reference read does, and
// both calls spend from one count of what the request reads of its documents
// (footnoteDocuments): the first takes the node's text first (graphNodeText), then each edge's
// excerpt in the order of edges, and the pin's call comes last, where the version it pins counts
// as one more document even when it is a version of the node's own document. A text of any
// further document keeps the tree of its stored text alone, as a text whose document cannot be
// read does, an ambiguous one the prefix of its first start, and an unplaced one the prefix of a
// text whose containers the block index does not record. The read of the containers reads no
// document (readGraphPrefixes), so the pin's call is the request's one read of the version the
// pin names, and its one parse of that version's markdown serves both the notes the pin's text
// calls and the containers of a pin that the parent tuples state none of. The request's order
// alone decides which documents are read, never what the process keeps of a parse, so the same
// request answers the same trees. A request that leaves a document unread logs one line with the
// count of them, and of the ambiguous and the unplaced texts they hold, once the pin's call is
// done, or once the first call is done where it reads no pin (footnoteDocuments.warnUnread).
func (s *server) readGraphFootnotes(ctx context.Context, node model.GraphNode, edges []refs.Edge, trees bool, prefixes *graphPrefixes) graphFootnotes {
	var footnotes graphFootnotes
	if !trees {
		return footnotes
	}
	var documents footnoteDocuments
	var keys []int
	var texts map[int]drawnText
	hold := func(key int, text drawnText) {
		if !text.ambiguous && !text.unplaced && !strings.Contains(text.text, "[^") {
			return
		}
		if texts == nil {
			texts = map[int]drawnText{}
		}
		keys = append(keys, key)
		texts[key] = text
	}
	block, ofDocument := graphDocumentBlock(node, "")
	if ofDocument {
		hold(graphNodeText, drawnText{block: block, text: node.Text, ambiguous: prefixes.nodeAmbiguous, unplaced: prefixes.nodeUnplaced})
	}
	for index, edge := range edges {
		if edge.Excerpt == nil {
			continue
		}
		if cutFrom, ok := graphDocumentBlock(edge.Node, edge.Excerpt.BlockID); ok {
			hold(index, drawnText{block: cutFrom, text: edge.Excerpt.Text})
		}
	}
	if texts != nil {
		var placed map[int]string
		footnotes.excerpts, placed = calledFootnotes(ctx, s, keys, texts, 0, &documents)
		footnotes.node = footnotes.excerpts[graphNodeText]
		delete(footnotes.excerpts, graphNodeText)
		if prefix, found := placed[graphNodeText]; found {
			prefixes.node = prefix
		}
	}
	if pin := node.Pin; ofDocument && pin != nil && (prefixes.pinAmbiguous || prefixes.pinUnplaced || strings.Contains(pin.Text, "[^")) {
		pinText := drawnText{block: block, text: pin.Text, ambiguous: prefixes.pinAmbiguous, unplaced: prefixes.pinUnplaced}
		pinned, placed := calledFootnotes(ctx, s, []int{graphNodeText}, map[int]drawnText{graphNodeText: pinText}, pin.Version, &documents)
		footnotes.pin = pinned[graphNodeText]
		if prefix, found := placed[graphNodeText]; found {
			prefixes.pin = prefix
		}
	}
	documents.warnUnread("GET /api/v1/references or /api/v2/references")
	return footnotes
}

// graphPrefixes is, for a read of the reference graph whose queried node is a document's block,
// what the block's containers write before each line of its texts after the first
// (containerIndex.place, rangedPrefix, documentBlockPrefix): node, before the lines of the
// block's text as it stands, and pin, before those of the text its pin recorded, as the block's
// containers stood at the pinned version. The read takes each off its text before it draws it
// (graphNodeRead.shape). A text no container holds, a text of one line, and every text of a node
// that is no document's block, has none. nodeAmbiguous and pinAmbiguous say whether that text is
// ambiguous, its bytes at two or more starts that container syntax allows in its outermost
// container's text, where two of those starts write different prefixes: its prefix is then the
// first start's until the read of its footnotes sets it from its document's parse
// (readGraphFootnotes). nodeUnplaced and pinUnplaced say whether that text is unplaced, its
// prefix left to its document's parse with no answer of its own from its placement, because the
// placement passed what the request had left of placementWorkMax, or, for the pin's text at a
// version older than the graph store's parent tuples, because nothing records the block's
// containers at that version: its prefix is then the one of a text whose containers the block
// index does not record until that read sets it so too.
type graphPrefixes struct {
	node, pin                   string
	nodeAmbiguous, pinAmbiguous bool
	nodeUnplaced, pinUnplaced   bool
}

// readGraphPrefixes is the prefixes of the texts of node that a read of the reference graph draws
// for a caller given trees (wantsDisplayTrees), where node is a document's block
// (graphDocumentBlock). The block's stored text is the document's markdown from its first byte to
// its last, so each of its lines after the first carries what the block's containers write, and
// the text alone cannot tell that prefix from what a list or a quote writes of its own: `- b`
// then `  - c` is a list whose item b holds a list, or, in a list item two columns in, a list of
// two items. So the prefix is read from the block index, which records the blocks that hold each
// block, and from the text it stores for the outermost of them, the block at the document's top
// level that holds it, and no document is read here. That container starts its line, so the line
// the block starts on is whole in its text, with what every container of the block writes on it
// (containerIndex.place), and the texts of the containers inside it are not read. Where the
// text's bytes stand at two or more starts that container syntax allows in that container's
// text, where two of those starts write different prefixes, the text is ambiguous: its prefix
// here is the first start's. Where its placement would pass what the request has left of
// placementWorkMax, the text is unplaced: its placement stops there, and its prefix here is the
// one of a text whose containers the block index does not record. The read of its footnotes takes
// the prefix of an ambiguous or an unplaced text from its document's parse instead, the node's at
// the latest version and the pin's at the version it pins, each in its place of the request's
// bound of documents (readGraphFootnotes).
//
// The node's text, where it holds more than one line, is read with the block's outermost
// container now (refs.OutermostContainers): a removed node has no text, and so none. The pin's
// text, where it holds more than one line, is read with the block's outermost container at the
// pinned version, which the graph store's parent tuples state as of that version's time, and
// with that container's text at that version (refs.OutermostContainerAt). Each is placed in the
// placement index of its container's text (heldContainer, documentBlockPrefix), which reads that
// text's bytes once and then tests each line of it in constant time, and the node's placement and
// the pin's spend from one placementWorkMax for the request, the node's first. The tuples' history
// starts at the graph store's release, so a version older than it has no such statement, and
// nothing records the block's containers at that version: the pin's text is then unplaced, with
// no placement, and its prefix here is the one of a text whose containers the block index does
// not record (fencePrefix). The read of its footnotes reads its containers from the parse of that
// version's markdown, with the ranges of its nested blocks, through the cache the footnotes are
// read through, keyed by the markdown's SHA-256 (footnoteParseOf, footnoteParse.Nested), as the
// pin's document in the request's bound of documents, taken last, where the one read and the one
// parse of that version serve the pin's notes too; past the bound the pin keeps the prefix it
// has here, and the request's one log line counts it (readGraphFootnotes,
// footnoteDocuments.warnUnread). So this read reads no document and parses no markdown, and only
// a pin whose text holds more than one line is left to that parse for its containers. Each text
// costs one statement. A statement that fails fails the read, as the statements that read the
// node do.
//
// A text whose containers the read does not learn takes the prefix the coverage and the results
// reads take: a typed block's text the prefix its closing fence carries, and any other text none,
// so it is drawn as it stands (documentBlockPrefix, fencePrefix). That is a text whose containers
// the block index or the parent tuples do not record, as for a block at the document's top level
// or one whose outermost container cannot be read, and an unplaced text, until the read of its
// footnotes sets its prefix from its document's parse, and for good where that parse gives it no
// range, as a parse that fails gives none, or where that read does not read its document. An
// edge's excerpt is drawn as its cut stands, and a caller given no trees reads nothing for them.
func (s *server) readGraphPrefixes(ctx context.Context, node model.GraphNode, trees bool) (graphPrefixes, error) {
	var prefixes graphPrefixes
	block, ofDocument := graphDocumentBlock(node, "")
	if !trees || !ofDocument {
		return prefixes, nil
	}
	// left is what the request has left of placementWorkMax, which the node's placement spends
	// first and the pin's after it.
	left := placementWorkMax
	if strings.Contains(node.Text, "\n") {
		outermost, err := refs.OutermostContainers(ctx, s.deps.Store.Pool, []refs.DocumentBlock{block})
		if err != nil {
			return graphPrefixes{}, err
		}
		placed := documentBlockPrefix(heldContainer(outermost.Of(block)), node.Text, &left)
		prefixes.node, prefixes.nodeAmbiguous, prefixes.nodeUnplaced = placed.prefix, placed.ambiguous, placed.unplaced
	}
	pin := node.Pin
	if pin == nil || !strings.Contains(pin.Text, "\n") {
		return prefixes, nil
	}
	outer, held, stated, err := refs.OutermostContainerAt(ctx, s.deps.Store.Pool, block, pin.Version)
	if err != nil {
		return graphPrefixes{}, err
	}
	if stated {
		placed := documentBlockPrefix(heldContainer(outer, held), pin.Text, &left)
		prefixes.pin, prefixes.pinAmbiguous, prefixes.pinUnplaced = placed.prefix, placed.ambiguous, placed.unplaced
		return prefixes, nil
	}
	prefixes.pin, prefixes.pinUnplaced = fencePrefix(pin.Text), true
	return prefixes, nil
}

// graphDocumentBlock is where the document's block stands that a read of the reference graph
// draws a text of for node: node itself where it is a document's block, whose parent is its
// document (refs.loadBlockNodes, refs.RemovedBlockNode), and the block blockID of node where node
// is a document and blockID names the block holding its mention that an excerpt was cut from
// (documentMentionExcerpts). Every other node answers false, a block of an ask, a comment or a
// message among them, whose parent is its item.
func graphDocumentBlock(node model.GraphNode, blockID string) (refs.DocumentBlock, bool) {
	switch {
	case node.Kind == "block" && node.Parent != nil && node.Parent.Kind == "artifact":
		return refs.DocumentBlock{ArtifactID: node.Parent.ID, BlockID: node.BlockID}, true
	case node.Kind == "artifact" && blockID != "":
		return refs.DocumentBlock{ArtifactID: node.ID, BlockID: blockID}, true
	}
	return refs.DocumentBlock{}, false
}

// wholeReference is ref with its item id, or its block id, written whole where the request
// wrote it short: the one item of the owner the reference names that carries the prefix, among
// the items who may see, of the projects of the caller r carries, read once the reference writes a
// short id (requestViewer, refs.Viewer.Projects), and of the direct messages a person at a browser
// (human) reads (refs.Viewer.Human). ok is false once it has written the answer itself, the 409 of
// a prefix two items or more carry.
//
// Which owner, and so which set the prefix names one of, is read from the reference by the one
// rule the index-time resolver reads it by (refs.PrefixScope): an ask's, a comment's or a
// message's within its issue, an ask's or a comment's written on a project document within that
// document, and a document block's among the blocks of the document the reference names, at the
// version it pins. A reference whose owner no scope holds is left as written: a block of an ask,
// a comment or a message, whose blocks are numbered (`b2`) and are no id a prefix shortens. A
// prefix nothing carries is left as written too, and the read answers the 404 it always did for
// a node it has no edge of.
func (s *server) wholeReference(w http.ResponseWriter, r *http.Request, ref text.Ref, who model.Actor, human bool) (text.Ref, bool) {
	block := ref.Kind == "block" && ref.Item == ""
	kind, scope, written, ok := refs.PrefixScope(mentions.Prefix{Ref: ref, Block: block})
	if !ok || !mentions.IsIDPrefix(written) {
		return ref, true
	}
	projects, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return ref, false
	}
	viewer := refs.Viewer{Human: human, Origins: s.deps.Origins, Projects: projects}
	// A prefix nothing carries is "" and no error, which this route leaves as written; so is one
	// only an item of a project the caller does not read carries, which is then answered alike.
	whole, err := wholeID(r.Context(), s.deps.Store.Pool, kind, scope, written, who, viewer)
	if err != nil {
		s.writeIDPrefixError(w, r, err)
		return ref, false
	}
	if whole == "" {
		return ref, true
	}
	if block {
		ref.Block = whole
	} else {
		ref.ID = whole
	}
	return ref, true
}

// referenceQuestions is the question map GET /api/v1/references/questions answers and the source
// filter of GET /api/v2/asks reads (readQuestionMap): the document one reference source's text
// belongs to, and the ask each question block of that document declares, which is what a `#id`
// written in that text names.
type referenceQuestions struct {
	Document  string              `json:"document"`
	Questions []referenceQuestion `json:"questions"`
}

// referenceQuestion is one question block of the document: the block id a `#id` writes, the
// whole id of the ask settlement made for it, and that ask's `dispatch://` address, the one the
// `#id`'s own edge is stored under (refs.AskRef). The address is empty for an ask no address
// names - one on an agent conversation's document - which a reader can name by its id alone.
type referenceQuestion struct {
	BlockID   string `json:"block_id"`
	Ask       string `json:"ask"`
	Reference string `json:"reference"`
}

// questionSourceKinds are the reference sources whose text belongs to a document, the kinds
// refs.ScopeOf reads: a document version, an ask, a comment and an issue message.
var questionSourceKinds = []string{"artifact", "ask", "comment", "message"}

// sourceQuestionsCacheControl lets a browser answer a repeat of an ask's, a comment's or a
// message's question map from its own cache for a minute. A page reads a source's map once, when
// its text mounts, and the document's map (kind=artifact) after that, which an event refreshes
// and which carries no cache header. A page loaded from an older build reads every source map it
// holds again on each document version and each ask event anywhere, and this is the one answer of
// the server that reaches such a page already open: its repeats within the minute stay in the
// browser. The map depends on who asks -
// refs.ScopeOf names a document only to a caller who may see it, and refs.QuestionMap leaves out
// the asks the caller may not see - and a browser keeps an answer by its URL, so the answer also
// says `Vary: Cookie` (sourceQuestionsVary): a person who signs in after another on the same
// browser profile reads the map again rather than the other person's.
const sourceQuestionsCacheControl = "private, max-age=60"

// sourceQuestionsVary is the request header a cached source map is kept under besides its URL:
// the session cookie that says who asks.
const sourceQuestionsVary = "Cookie"

// getReferenceQuestions answers the question map a `#id` in one source's text resolves against:
// the document that text belongs to, then that document's question blocks (readQuestionMapWithTag).
// The page that renders a text reads it once for the whole text, as the indexing resolver does,
// rather than once per `#id`.
//
// ?id= takes a whole uuid or an id written short, resolved among every source of its kind, as
// the routes that take an id in their path do (resolveIDPrefixes): one match is read, a prefix
// two sources or more carry is 409 ID_AMBIGUOUS, and one nothing carries is the 404 of a source
// whose text belongs to no document, which is also the answer for a direct message and for any
// source that is on no document. The id arrives in the query string, which the prefix layer
// does not touch: that layer rewrites path values alone, so a prefix is resolved here. A whole
// uuid written in one of uuid.Parse's other spellings is read as its canonical id, so
// `urn:uuid:<uuid>` answers as the canonical id answers.
//
// A 200 read by a whole id carries a sealed ETag (question_map_etag.go) unless the map is of a
// document the reader may not see or no row holds, holds a copy whose source only its opening line
// names, or the read met a row in a shape no route writes (questionMapTag), and a read whose
// If-None-Match holds a tag whose revisions all stand answers 304 from one statement over the
// question-map revision tables.
func (s *server) getReferenceQuestions(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	who := actor.Recorded()
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if !slices.Contains(questionSourceKinds, kind) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidKind,
			"kind %q is not one of %s", kind, strings.Join(questionSourceKinds, ", ")))
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "id is required"))
		return
	}
	trees := wantsDisplayTrees(r)
	var canonicalID string
	if !mentions.IsIDPrefix(id) {
		if parsed, parseErr := uuid.Parse(id); parseErr == nil {
			canonicalID = parsed.String()
		}
	}
	// The caller's projects are read once for the request, by the tag check or the read,
	// whichever needs them first (withRequestViewer).
	r = requestWithViewer(r, actor)
	// aad binds a whole-id read's tags, the one it checks and the one it seals: nil for a read by a
	// prefix, or where the seal has no key.
	var aad []byte
	if canonicalID != "" && s.questionMapSeal.ready() {
		aad = s.questionMapAAD(trees, kind, canonicalID, who)
		matchedETag, notModified, checkErr := s.checkQuestionMapNotModified(r.Context(), aad, r.Header.Values("If-None-Match"))
		if checkErr != nil {
			s.writeHandlerError(w, r, checkErr)
			return
		}
		if notModified {
			w.Header().Set("ETag", matchedETag)
			if kind != "artifact" {
				w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
				w.Header().Add("Vary", sourceQuestionsVary)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	answer, tagState, ok := s.readQuestionMapWithTag(w, r, actor, kind, id, human)
	if !ok {
		return
	}
	if tagState != nil && aad != nil {
		if etag, sealErr := s.questionMapSeal.seal(aad, *tagState); sealErr == nil {
			w.Header().Set("ETag", etag)
		}
	}
	if kind != "artifact" {
		w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
		w.Header().Add("Vary", sourceQuestionsVary)
	}
	WriteJSON(w, http.StatusOK, answer)
}

// readQuestionMapWithTag is the question map of the source kind and id name, as
// getReferenceQuestions describes it, with the state a 200's ETag seals (questionMapTag): nil for a
// read by an id prefix and for a map that carries no tag. The id is resolved where it is written
// short (questionSourceID), the map is read and held to the grants the caller holds where it is
// read (readSourceQuestionMap), and answered or refused as answerQuestionMap says. caller is the
// request's credential as optionalActor resolves it, whose recorded actor the map is read for. It
// writes a refusal itself and answers false.
func (s *server) readQuestionMapWithTag(
	w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool,
) (referenceQuestions, *questionMapTagState, bool) {
	isPrefix := mentions.IsIDPrefix(id)
	id, ok := s.questionSourceID(w, r, caller, kind, id, human)
	if !ok {
		return referenceQuestions{}, nil, false
	}
	scope, mapMeta, err := s.readSourceQuestionMap(r.Context(), caller.Recorded(), kind, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return referenceQuestions{}, nil, false
	}
	answer, err := answerQuestionMap(kind, id, scope, mapMeta)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return referenceQuestions{}, nil, false
	}
	if isPrefix {
		return answer, nil, true
	}
	return answer, questionMapTag(kind, scope, mapMeta), true
}

// questionSourceID is id, the id of a source of kind kind, written whole: an id written short
// (mentions.IsIDPrefix) is resolved among the sources of its kind the caller sees, by the projects
// of the request's read of what its caller sees (requestViewer), as the prefix layer resolves an id
// in a path (resolveIDPrefixes), and a prefix nothing carries is left as written, so the map's read
// answers the 404 of a source whose text belongs to no document. It reads on the pool, so a caller
// calls it before it opens the snapshot it reads the map in: the pool gives a caller holding a
// connection no second one. A short id that names a source of a project the caller lost since that
// read names no map the caller is answered: the map is held to the grants read where the map is
// read (readSourceQuestionMap). caller is the request's credential as
// optionalActor resolves it. A prefix two sources carry, and a database that could not be read,
// are refused here (writeIDPrefixError), and it answers false.
func (s *server) questionSourceID(w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool) (string, bool) {
	if !mentions.IsIDPrefix(id) {
		return id, true
	}
	r = requestWithViewer(r, caller)
	projects, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	whole, err := wholeID(r.Context(), s.deps.Store.Pool, kind, refs.Scope{}, id, caller.Recorded(),
		refs.Viewer{Human: human, Origins: s.deps.Origins, Projects: projects})
	if err != nil {
		s.writeIDPrefixError(w, r, err)
		return "", false
	}
	if whole == "" {
		return id, true
	}
	return whole, true
}

// readQuestionMap is the question map of the source kind and id name, its id written whole
// and read on q, a read-only repeatable-read snapshot its caller holds, for who,
// and held to viewer, the grants of the caller read in that same snapshot (sourceQuestionMapIn),
// then answered or refused as answerQuestionMap says. The source filter of GET /api/v2/asks
// (listAsksV2) reads the source ID, map, viewer, and asks in one snapshot and
// answers no validator. A refusal is its error, the 404 of a source on no document or the 410 of
// a deleted document, for its caller to write.
func (s *server) readQuestionMap(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (referenceQuestions, error) {
	scope, mapMeta, err := s.sourceQuestionMapIn(ctx, q, viewer, who, kind, id)
	if err != nil {
		return referenceQuestions{}, err
	}
	return answerQuestionMap(kind, id, scope, mapMeta)
}

// answerQuestionMap is the answer for the map mapMeta of scope's document, read for the source of
// kind kind and id id and held to the caller's grants (holdQuestionMapTo): the 404 of a source
// whose text belongs to no document where scope names none, and otherwise the document and the
// ask each of its question blocks declares, in block order. The map is read from the document's
// latest version, so a document its delete marked is refused 410 ARTIFACT_DELETED, as every read
// of its text is, by artifactDeletedError over the mark the map's own statement reads
// (refs.QuestionMapMeta's DeletedAt and DeletedBy), so the refusal costs no statement of its own.
// Only a reader who may see the document is refused: the refusal names it and says who deleted it
// and when, so a reader who may not see it is answered as for any document hidden from them,
// deleted or not (questionMapTag), as an id no row holds is answered, with no question.
func answerQuestionMap(kind, id string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (referenceQuestions, error) {
	if scope.Document == "" {
		return referenceQuestions{}, errorf(apicode.NotFound, "the text of %s %s belongs to no document", kind, id)
	}
	if mapMeta.Visible {
		if err := artifactDeletedError(model.Artifact{
			Slug: mapMeta.Slug, Name: mapMeta.Name, DeletedAt: mapMeta.DeletedAt, DeletedBy: mapMeta.DeletedBy,
		}); err != nil {
			return referenceQuestions{}, err
		}
	}
	answer := referenceQuestions{Document: scope.Document, Questions: make([]referenceQuestion, 0, len(mapMeta.Questions))}
	for blockID, ask := range mapMeta.Questions {
		answer.Questions = append(answer.Questions, referenceQuestion{
			BlockID: blockID, Ask: ask.ID, Reference: refs.AskRef(ask),
		})
	}
	slices.SortFunc(answer.Questions, func(left, right referenceQuestion) int {
		return strings.Compare(left.BlockID, right.BlockID)
	})
	return answer, nil
}

// holdQuestionMapTo is scope and mapMeta, the map of scope's document read for a source of kind
// kind, held to viewer, the grants of the caller it is read for: a document of a project viewer
// does not read (viewerReads) is answered as one no row holds, read by its id a map with no
// question and no validator, and read through a source of another kind the 404 of a source on no
// document. A document of no project is left as it is read.
func holdQuestionMapTo(viewer model.Viewer, kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (refs.ScopeMeta, refs.QuestionMapMeta) {
	if mapMeta.ProjectKey == "" || viewerReads(viewer, mapMeta.ProjectKey) {
		return scope, mapMeta
	}
	if kind != "artifact" {
		scope.Document = ""
	}
	return scope, refs.QuestionMapMeta{}
}

// readSourceQuestionMap reads the scope of the source kind and id name and the question map of
// its document, held to the caller's grants (sourceQuestionMapIn), for GET
// /api/v1/references/questions. Its scope's Document is "" only for an ask, comment or message
// source whose text belongs to no document the caller may see (refs.ScopeOf, holdQuestionMapTo),
// and for a kind=artifact id that is no whole uuid; a whole-uuid kind=artifact keeps its own id as
// Document even when the document is missing or hidden from the caller, and questionMapTag then
// returns nil so it answers 200 with [] and no ETag.
//
// A document is its own scope, and its map's own statement is sent on the pool alone: a map that
// holds no copy is read in that one statement, with no transaction, and held to the request's read
// of what its caller sees (requestViewer), as every row a handler reads on the pool is. A map that
// holds one is read again, both statements in one read-only repeatable-read transaction, since the
// copy's ask is read in a statement of its own. Any other source reads its scope and its map, and
// their copies, in one such transaction. A transaction reads the caller's grants first, in its own
// snapshot (snapshotViewerOf), and holds the map to them: a caller who lost the document's project
// after the sight gate's read, which judged the request before the snapshot opened, is answered as
// for a document of a project it never read, whatever the snapshot holds of it.
func (s *server) readSourceQuestionMap(ctx context.Context, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope := refs.ScopeMeta{Document: parsed.String()}
		mapMeta, err := refs.QuestionMap(ctx, s.deps.Store.Pool, who, scope.Document, s.questionBlocksCache)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
		if !mapMeta.HasPendingCopies() {
			if mapMeta.ProjectKey == "" {
				return scope, mapMeta, nil
			}
			viewer, err := s.requestViewer(ctx)
			if err != nil {
				return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
			}
			scope, mapMeta = holdQuestionMapTo(viewer, kind, scope, mapMeta)
			return scope, mapMeta, nil
		}
		if hooks := s.questionMapHooks; hooks != nil && hooks.beforeCopySnapshot != nil {
			hooks.beforeCopySnapshot()
		}
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	scope, mapMeta, err := s.sourceQuestionMapIn(ctx, tx, viewer, who, kind, id)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	return scope, mapMeta, tx.Commit(ctx)
}

// sourceQuestionMapIn reads, on q, a read-only repeatable-read transaction, the scope of the
// source kind and id name (refs.ScopeOf; a kind=artifact source is its own scope, and an id of it
// that is no whole uuid names none) and the question map of its document (refs.QuestionMap, then
// refs.QuestionMapCopies where the map holds a copy), every statement a tag's revisions and the
// body are read from in that one snapshot, and holds the map to viewer (holdQuestionMapTo), the
// grants of the caller read in the same snapshot, so no row the snapshot reads of a project the
// caller no longer reads is answered.
func (s *server) sourceQuestionMapIn(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	hooks := s.questionMapHooks
	var scope refs.ScopeMeta
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope.Document = parsed.String()
	} else {
		var err error
		if scope, err = refs.ScopeOf(ctx, q, who, kind, id); err != nil || scope.Document == "" {
			return scope, refs.QuestionMapMeta{}, err
		}
		if hooks != nil && hooks.afterScope != nil {
			hooks.afterScope()
		}
	}
	mapMeta, err := refs.QuestionMap(ctx, q, who, scope.Document, s.questionBlocksCache)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	if mapMeta.HasPendingCopies() {
		if hooks != nil && hooks.beforeCopy != nil {
			hooks.beforeCopy()
		}
		if mapMeta, err = refs.QuestionMapCopies(ctx, q, who, mapMeta); err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
	}
	scope, mapMeta = holdQuestionMapTo(viewer, kind, scope, mapMeta)
	return scope, mapMeta, nil
}

// questionMapTag is the state the ETag of a 200 seals for the map mapMeta of scope's document,
// read for the source of kind kind, or nil for a map that carries none: the map of a document the
// reader may not see, read as kind artifact, answers as one no row holds does, so neither carries
// a validator (a source of another kind on such a document answers 404 before it is read here);
// nor does a map holding a copy whose source only its opening line names or whose source ask the
// read found on no document or not at all, nor one a comment's walk to it left its own owner for.
// The owner whose revision the tag holds is the document's own for a document version, else the
// source's.
func questionMapTag(kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) *questionMapTagState {
	if !mapMeta.Stored || !mapMeta.Visible || scope.CrossedOwner || mapMeta.NoTagOpeningLineOnly || mapMeta.NoTagUnbackedCopy {
		return nil
	}
	state := &questionMapTagState{
		DocID:      scope.Document,
		DocRev:     mapMeta.DocumentRev,
		ProjectKey: mapMeta.ProjectKey,
		ProjectRev: mapMeta.ProjectRev,
		CopyDocs:   copySourceDocsToTag(mapMeta.CopySourceDocs),
	}
	if kind == "artifact" {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = mapMeta.OwnerIssueKey, mapMeta.OwnerArtifactID, mapMeta.OwnerRev
	} else {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = scope.OwnerIssueKey, scope.OwnerArtifactID, scope.OwnerRev
	}
	return state
}

// sinceHorizon is the horizon a since read caps at: H once an observation taken after the call is
// proven safe (Horizon.Await), so H is at or above every event committed before the read. Safe
// alone would not do: an observation is proven only by a later one, so on a process where
// nothing else observes (no event stream has started the relay, no Delivery page the hub) the
// first read after boot or a Reset would answer H = 0, and each later read stop at the previous
// read's observation, however old. Await takes longer than an observation or two only while an
// event write of this database holds the horizon back; past referencesSinceWait, with the request
// still live, the read takes the horizon as an observation started after that finds it, and a
// mention above it waits for a later read (Horizon.AwaitWithin). Either way the read answers only
// once the persist write of each observation it started has ended, the one started before
// referencesSinceWait passed included. A request that ends first answers its own cancellation.
func (s *server) sinceHorizon(ctx context.Context) (int64, error) {
	wait, cancel := s.clock().WithTimeout(ctx, referencesSinceWait)
	defer cancel()
	return s.horizon().AwaitWithin(ctx, wait)
}

// blockReferenceNode is the block node ref names (query addresses it), with its whole current
// text. A block no current version of its document holds is the block its moved_to tuples reach
// (movedBlockNode), and answers 404 where they reach none, unless ref is pinned to a version N
// that held it: the node then carries what N recorded (model.BlockPin), "unchanged"
// or "changed" by comparing the current text with N's, or "removed" with the version that deleted
// it, as a node with no text or changed version whose facts are a removed block's
// (refs.RemovedBlockNode); a pin to a current block carries the current block's facts. A pin to
// a version the document lacks, to one whose blocks are not on record (an older build wrote it and
// none indexed it) or to one that did not hold the block answers 404, each saying which. A block
// of a document its delete marked answers 410 ARTIFACT_DELETED, pinned or not, as every other read
// of its text does (artifactDeletedError), unless the reader may not see the block: a block who
// may not see answers, pinned or not and deleted or not, what an address nobody holds answers
// (refs/visibility.go).
//
// An unpinned block of a document whose block index is owed is documentBlockNode's (blockWithText):
// the node of a decision or a reading the store holds and the owed version holds, with its whole
// text as that version holds it and the last change the index records for it when it indexes that
// version, or 409 BLOCK_INDEX_OWED; a block who may not see, of a document who may see, answers
// that 409 as a block id the document does not hold answers it, and once the document is indexed
// both answer as a block no current version holds. A pinned one is read as pinnedBlockNode reads
// any, from the record the index holds of the version it pins: a pin at the owed version itself,
// which the index has not recorded, is its 404 of a version with no record of its blocks until an
// index pass records that version.
//
// It reads the document first (documentAtAddress), before it reads a block's text or its pin, so
// a document the caller (who) may not see, or that no row stands for at its address, answers its
// 404 ahead of every pinned-block answer above.
func (s *server) blockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.deps.Store.Pool
	documentKey, _, _ := strings.Cut(query.ID, "#")
	document, found, err := documentAtAddress(ctx, pool, who, documentKey)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, errorf(apicode.NotFound, "no document at %s", documentKey)
	}
	if document.DeletedAt != nil {
		// Visibility first: a block reserved for another author answers what an address nobody
		// holds answers, even on a deleted document (refs/visibility.go).
		var hidden bool
		if err := pool.QueryRow(ctx, `select not `+refs.VisibleKind("block", "$1", "$2"),
			query.ID, refs.VisibilityArg(who)).Scan(&hidden); err != nil {
			return model.GraphNode{}, fmt.Errorf("read whether the reader may see block %s: %w", query.ID, err)
		}
		if hidden {
			if ref.Pin == 0 {
				return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
			}
			return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
		}
		artifact, err := loadArtifactRowByID(ctx, pool, document.ID)
		if err != nil {
			return model.GraphNode{}, err
		}
		if refusal := artifactDeletedError(artifact); refusal != nil {
			return model.GraphNode{}, refusal
		}
	}
	if ref.Pin != 0 {
		node, current, err := refs.Node(ctx, pool, who, "block", query.ID, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		return pinnedBlockNode(ctx, pool, who, document, node, current, query.ID, ref)
	}
	node, current, err := s.blockWithText(ctx, who, query.ID)
	if err != nil || current {
		return node, err
	}
	return s.movedBlockNode(ctx, who, query.ID, ref, document)
}

// blockWithText is the block of a document whose node id is address, read for who as every route
// reads one (documentBlockNode), with its whole text, and found false where who may see no such
// block. Where the document's block index stands that text is the index's (refs.CurrentBlockText);
// where it is owed it is the owed version's (owedBlockText), and the block takes the last change
// the index records for it when it indexes that version (refs.KeepUnchangedVersion). A block whose
// node the store holds but which the owed version does not hold - a decision or a reading an
// earlier version's typed-node pass left standing, where the owed version's write ran none (refs'
// writeStatedBlock) - is 409 BLOCK_INDEX_OWED (blockIndexOwed), as any other block of that version
// the store holds no node of is, where its node alone would answer it with no text.
func (s *server) blockWithText(ctx context.Context, who model.Actor, address string) (model.GraphNode, bool, error) {
	pool := s.deps.Store.Pool
	node, found, owed, err := documentBlockNode(ctx, pool, who, "", address)
	if err != nil || !found || node.Parent == nil {
		return model.GraphNode{}, false, err
	}
	if !owed {
		node.Text, err = refs.CurrentBlockText(ctx, pool, node.Parent.ID, node.BlockID)
		return node, true, err
	}
	text, held, err := s.owedBlockText(ctx, node.Parent.ID, node.ChangedVersion, node.BlockID)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	if !held {
		return model.GraphNode{}, false, blockIndexOwed(node.Document, node.Ref, node.ChangedVersion)
	}
	node.Text = text
	err = refs.KeepUnchangedVersion(ctx, pool, &node)
	return node, true, err
}

// owedBlockText is the whole text of block blockID of the document artifactID at version, the
// version its block index owes, and held false where that version does not hold the block: the
// block's text in the version's stored text, read through the accessor (versions.Text) and
// admitted by the schema version it declares before the parse, cut as the block index cuts a
// version's stored text. A file version, a version that declares a schema version this build does
// not read and a version that does not read back hold no block, so blockWithText answers each 409
// BLOCK_INDEX_OWED. The server parses each version once for its process and holds the versions it
// read last (refs.VersionTexts), so the first read of each owed version pays the parse and a later
// one reads nothing.
//
// The block-index reconciliation (docs' indexOwedDocument) indexes that version from the document
// the server serves (docs.Service.TextWithBlocks): it skips the document while a settlement is
// pending and the served document differs from the version, indexes the version's stored text
// (versions.TextOf) where the served document does not read or is empty, and otherwise indexes
// the served document, differing from the version or not. This read answers the stored version
// alone: edits the served document holds that no version holds yet answer nothing here, and where
// the served document differs from the version with no settlement pending, the reconciliation
// records the served document's text and this read the version's until it runs.
func (s *server) owedBlockText(ctx context.Context, artifactID string, version int, blockID string) (string, bool, error) {
	return s.owedVersionTexts.BlockText(ctx, s.deps.Store.Pool, artifactID, version, blockID)
}

// pinnedBlockNode is block nodeID of document read at the version ref pins (ref.Pin is not 0), as
// a reference pinned to it reads it (blockReferenceNode), where node and current are what refs.Node
// answered for nodeID: the block with what that version recorded of it (model.BlockPin). A
// block no current version holds is the node RemovedBlockNode builds, and a pin to a version the
// document lacks, to one whose blocks are not on record or to one that did not hold the block
// answers 404, each saying which. The lens read reads a pinned address the same way
// (lensReadNode).
func pinnedBlockNode(ctx context.Context, q store.Queryer, who model.Actor, document, node model.GraphNode, current bool, nodeID string, ref text.Ref) (model.GraphNode, error) {
	at, err := refs.BlockTextAt(ctx, q, document.ID, ref.Block, ref.Pin)
	if err != nil {
		return model.GraphNode{}, err
	}
	// refs.Node answers a block reserved for another author exactly as it answers one no current
	// version holds, so such a block reaches the branch below as removed, and BlockTextAt reads a
	// version's record of it for nobody in particular. Whether who may see it is the block's own
	// predicate's to say (refs.VisibleKind, the one every read of a block binds): a block who may
	// not see answers what an address nobody holds answers, the 404 of a version that did not
	// hold it, and its text, its removal and its existence stay unsaid.
	hidden := false
	if !current && at.Text != nil {
		if err := q.QueryRow(ctx, `select not `+refs.VisibleKind("block", "$1", "$2"),
			nodeID, refs.VisibilityArg(who)).Scan(&hidden); err != nil {
			return model.GraphNode{}, fmt.Errorf("read whether the reader may see block %s: %w", nodeID, err)
		}
	}
	switch {
	case !at.Exists:
		return model.GraphNode{}, errorf(apicode.NotFound, "no version %d of %s", ref.Pin, document.Ref)
	case !at.Indexed && at.Earliest == 0:
		return model.GraphNode{}, errorf(apicode.NotFound, "version %d of %s has no record of its blocks; no version of it has one yet", ref.Pin, document.Ref)
	case !at.Indexed:
		return model.GraphNode{}, errorf(apicode.NotFound, "version %d of %s has no record of its blocks; the earliest is version %d", ref.Pin, document.Ref, at.Earliest)
	case at.Text == nil, hidden:
		return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
	}
	blockRef := refs.BlockRef(document.Ref, ref.Block)
	pin := &model.BlockPin{Version: ref.Pin, Ref: blockRef + "@v" + strconv.Itoa(ref.Pin), Text: *at.Text}
	if !current {
		pin.State, pin.RemovedVersion = "removed", at.RemovedVersion
		removed, err := refs.RemovedBlockNode(ctx, q, document, nodeID, ref.Block, at.RemovedVersion)
		if err != nil {
			return model.GraphNode{}, err
		}
		removed.Pin = pin
		return removed, nil
	}
	if node.Text, err = refs.CurrentBlockText(ctx, q, document.ID, ref.Block); err != nil {
		return model.GraphNode{}, err
	}
	pin.State = "unchanged"
	if node.Text != pin.Text {
		pin.State = "changed"
	}
	node.Pin = pin
	return node, nil
}

// movedBlockNode is the block an address no current version holds moved to: the block the
// address's moved_to tuples reach (graphstore.MovedTo), named by its own
// address and carrying its whole current text, so a citation written before the block moved reads
// the block where it stands now. A chain that ends at an ask - the heading of a decisions
// document's section that cites an answered ask a person removed from its spec - answers that
// ask's own node, as a reference of the ask's address reads it, which holds its question and the
// person's answer. Where no move reaches a block or an ask, and where who may not see the one it
// reaches, it answers the 404 of a block no current version holds, naming the address asked, so a
// move says nothing of a node the reader may not see. The edges the read lists beside it are
// those at the address asked: the citations of that address. The block a move reaches is read as
// an address of it is (blockWithText), so one of a document whose block index is owed answers as
// it does there: a decision or a reading through its node, any other block 409 BLOCK_INDEX_OWED.
func (s *server) movedBlockNode(ctx context.Context, who model.Actor, address string, ref text.Ref, document model.GraphNode) (model.GraphNode, error) {
	pool := s.deps.Store.Pool
	noBlock := errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
	reached, moved, err := graphstore.MovedTo(ctx, pool, address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !moved {
		return model.GraphNode{}, noBlock
	}
	if reached.Ask != "" {
		node, found, err := refs.Node(ctx, pool, who, graphstore.KindAsk, reached.Ask, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		if !found {
			return model.GraphNode{}, noBlock
		}
		return node, nil
	}
	node, found, err := s.blockWithText(ctx, who, reached.Address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, noBlock
	}
	return node, nil
}

// movedDocumentNode is the lens the address of the document stored at refKey moved to: the lens
// the pre-mortem conversion wrote in the place of the document it retired (api.ConvertPremortem),
// which the moved_to from the document's address reaches (graphstore.MovedTo). It is answered as a
// moved block's old address answers the block it reached (movedBlockNode): the node the move
// reaches, named by its own address, and the edges the read lists beside it are those at the
// address asked, the citations of the document. found is false where the address moved to no lens
// that stands, and where who may not see the lens, and the read then answers the address as it
// would with no move - the document, or a retired document's issue (refs.loadArtifactNodes) - so
// a move says nothing of a lens the reader may not see.
func (s *server) movedDocumentNode(ctx context.Context, who model.Actor, refKey string) (model.GraphNode, bool, error) {
	pool := s.deps.Store.Pool
	reached, moved, err := graphstore.MovedTo(ctx, pool, refKey)
	if err != nil || !moved {
		return model.GraphNode{}, false, err
	}
	return refs.Node(ctx, pool, who, graphstore.KindLens, reached.Lens, true)
}

// documentAtAddress is the document stored at refKey, as a read of its blocks needs it: the node
// refs.Node answers for the address, or, where the address is a retired document's, which refs
// answers as the document's issue (refs.loadArtifactNodes), the document itself, read by its uuid,
// since a retired document's blocks and versions stay readable.
func documentAtAddress(ctx context.Context, q store.Queryer, who model.Actor, refKey string) (model.GraphNode, bool, error) {
	document, found, err := refs.Node(ctx, q, who, graphstore.KindArtifact, refKey, true)
	if err != nil || !found || document.Kind == graphstore.KindArtifact {
		return document, found, err
	}
	var id string
	if err := q.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, refKey).Scan(&id); err != nil {
		return model.GraphNode{}, false, fmt.Errorf("read the retired document at %s: %w", refKey, err)
	}
	return refs.Node(ctx, q, who, graphstore.KindArtifact, id, false)
}

// itemBlockReferenceNode is the block node ref, a part of an ask or a block of a comment or a
// message, names (query addresses it), with its whole current text (refs.CurrentItemBlockText). A
// block no current revision of its item holds answers 404, as a document's does, unless ref is
// pinned to a revision N of its ask or comment that held it: the node then carries what N
// recorded (model.BlockPin, its Version the revision), "unchanged" or "changed" by comparing the
// current text with N's, or "removed" with the revision that removed it (RemovedVersion), as a
// node with no text or changed revision whose facts are a removed block's
// (refs.RemovedItemBlockNode). A pin past the item's current revision, or to one that did not
// hold the block, answers 404, each saying which. A message records no revisions, not even for an
// edit of its body, so there is no revision to pin a message's block to and no reference pins one
// (parseReferencesQuery refuses one).
//
// A block of a post its author deleted is gone with the body: the delete indexes the empty body,
// which takes every block out of the post (planEditedItem, in clearDeletedPostBody), and clears
// the text each revision recorded (refs.TombstoneItem). So each 404 a read of it can reach - no
// current block, no recorded text at the pin, and a pin past the current revision - names the
// deletion as well (itemBlockNotFound): every read of a deleted post says that it is deleted and
// gives no part of what it said.
//
// An item of a project viewer, the projects the request's caller reads now, does not read is
// answered as an item no row holds, before anything more of it is read: no block, revision or
// delete mark of it is read for the caller.
func (s *server) itemBlockReferenceNode(ctx context.Context, who model.Actor, viewer model.Viewer, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.deps.Store.Pool
	kind := refs.ItemKind(ref.Item)
	noun := itemBlockNoun(ref.Item)
	item, found, err := refs.Node(ctx, pool, who, ref.Item, ref.ID, true)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found || unreadProject(viewer, item.Project) {
		return model.GraphNode{}, errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID)
	}
	hidden, err := unreadReferenceFile(ctx, pool, viewer, referenceFileSource(item))
	if err != nil {
		return model.GraphNode{}, err
	}
	if hidden {
		return model.GraphNode{}, errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID)
	}
	node, current, err := refs.Node(ctx, pool, who, query.Kind, query.ID, true)
	if err != nil {
		return model.GraphNode{}, err
	}
	if current {
		if node.Text, err = refs.CurrentItemBlockText(ctx, pool, kind, query.ID); err != nil {
			return model.GraphNode{}, err
		}
	}
	if ref.Pin == 0 {
		if !current {
			return model.GraphNode{}, itemBlockNotFound(ctx, pool, kind, item.ID,
				fmt.Sprintf("no %s %q in %s %s", noun, ref.Block, ref.Item, item.ID))
		}
		return node, nil
	}
	return pinnedItemBlockNode(ctx, pool, who, item, node, current, query.ID, ref)
}

// pinnedItemBlockNode is block nodeID of item, an ask or a comment, read at the revision ref pins
// (ref.Pin is not 0), as a reference pinned to it reads it (itemBlockReferenceNode), where node and
// current are what refs.Node answered for nodeID, its text the current one: the block with what
// that revision recorded of it (model.BlockPin). A block no current revision holds is the node
// refs.RemovedItemBlockNode builds, and a pin past the item's current revision or to one that did
// not hold the block answers 404, each saying which. The lens read reads a pinned address of an
// item's block the same way (lensReadNode).
func pinnedItemBlockNode(ctx context.Context, q store.Queryer, who model.Actor, item, node model.GraphNode, current bool, nodeID string, ref text.Ref) (model.GraphNode, error) {
	kind := refs.ItemKind(ref.Item)
	noun := itemBlockNoun(ref.Item)
	at, err := refs.ItemBlockAt(ctx, q, kind, item.ID, ref.Block, ref.Pin)
	if err != nil {
		return model.GraphNode{}, err
	}
	switch {
	case ref.Pin > at.Current:
		return model.GraphNode{}, itemBlockNotFound(ctx, q, kind, item.ID,
			fmt.Sprintf("no revision %d of %s %s; its current revision is %d", ref.Pin, ref.Item, item.ID, at.Current))
	case at.Text == nil:
		return model.GraphNode{}, itemBlockNotFound(ctx, q, kind, item.ID,
			fmt.Sprintf("no %s %q in %s %s at revision %d", noun, ref.Block, ref.Item, item.ID, ref.Pin))
	}
	pin := &model.BlockPin{Version: ref.Pin, Ref: refs.BlockRef(item.Ref, ref.Block) + "@v" + strconv.Itoa(ref.Pin), Text: *at.Text}
	if !current {
		removed, held, err := refs.RemovedItemBlockNode(ctx, q, who, kind, nodeID, at.RemovedRevision)
		if err != nil {
			return model.GraphNode{}, err
		}
		if !held {
			return model.GraphNode{}, errorf(apicode.NotFound, "no %s %q in %s %s", noun, ref.Block, ref.Item, item.ID)
		}
		pin.State, pin.RemovedVersion = "removed", at.RemovedRevision
		removed.Pin = pin
		return removed, nil
	}
	pin.State = "unchanged"
	if node.Text != pin.Text {
		pin.State = "changed"
	}
	node.Pin = pin
	return node, nil
}

// itemBlockNoun is what one block of an item of kind is called where a refusal names it: a part
// of an ask, a block of a comment or a message.
func itemBlockNoun(kind string) string {
	if kind == string(refs.ItemAsk) {
		return "part"
	}
	return "block"
}

// itemBlockNotFound is the 404 a block reference answers when the item holds no such block:
// `missing`, the words the read's own case wrote, and after them the deletion when the item is
// a post its author withdrew. The delete clears the body, takes every block out of the post by
// indexing the empty body (planEditedItem, in clearDeletedPostBody) and clears the text each
// revision recorded (refs.TombstoneItem), so a read of a deleted post's block would otherwise
// say that the block is missing and leave the deletion unsaid, where every read of the post
// says that it is deleted. The status stays 404: the reference names a node no read can give,
// which is what NOT_FOUND says here, and the words match deletedPostError's
// (handler_errors.go), written again here under that 404. The mark is read on this path alone, so
// a reference to a block that is there costs no query for it, and through q, the queryer the read
// that missed the block reads with, so the lens read's reads of a pinned block
// (pinnedItemBlockNode, from lensReadNode) take it on their own transaction.
func itemBlockNotFound(ctx context.Context, q store.Queryer, kind refs.ItemKind, itemID, missing string) error {
	deleted, err := postIsDeleted(ctx, q, kind, itemID)
	if err != nil {
		return err
	}
	if deleted {
		return errorf(apicode.NotFound, "%s: this %s is deleted", missing, kind)
	}
	return errorf(apicode.NotFound, "%s", missing)
}

// postIsDeleted reports whether comment or message itemID carries a delete mark (deleted_at).
// A comment and a message are the only posts a delete marks - the columns are theirs alone
// (20261110224508_post_corrections.up.sql) - so an ask, the third item kind, answers false and
// reads nothing. The table of a kind is refs', which owns the map of an item kind to its
// storage (refs.ItemKind.ItemTable), as postHistoryOwner reads it. A row deleted outright
// between the caller's read and this one answers false, and the caller's own refusal then
// stands as it wrote it.
func postIsDeleted(ctx context.Context, q store.Queryer, kind refs.ItemKind, itemID string) (bool, error) {
	if kind != refs.ItemComment && kind != refs.ItemMessage {
		return false, nil
	}
	items, _, err := kind.ItemTable()
	if err != nil {
		return false, err
	}
	var deleted bool
	if err := q.QueryRow(ctx, `
		select deleted_at is not null from `+items+` where id = $1
	`, itemID).Scan(&deleted); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("read the delete mark of %s %s: %w", kind, itemID, err)
	}
	return deleted, nil
}

// blockPin is a trailing `@v<N>` pin, as a block reference writes one.
var blockPin = regexp.MustCompile(`@v[0-9]+$`)

// pinsAMessageBlock reports whether raw, a reference text.ParseRef refused, is a block of a
// message pinned to a revision: the grammar reads none, since a message records no revisions.
func pinsAMessageBlock(raw string, origins text.Origins) bool {
	unpinned := blockPin.ReplaceAllString(raw, "")
	if unpinned == raw {
		return false
	}
	ref, ok := text.ParseRef(unpinned, origins)
	return ok && ref.Kind == "block" && ref.Item == "message"
}

// parseRequestRef reads one reference a request names - a ?to= or ?from=, or one ?ref= of the
// batched read - by text.ParseRef, so a node is read whatever the length of its name: the target
// bound decides only what text indexes, and a node no index holds an edge to simply has fewer
// edges. Anything else is 400 INVALID_REFERENCE naming the value, with its own sentence for a
// pinned block of a message, which the grammar reads as no reference at all. So is a party - an
// agent's session, a role or a person - which the grammar reads but the graph holds no node for
// (refs.TargetOf): each caller reads the graph, which has no edge of one in either direction and
// no name for one, so every reference this answers has a target.
func parseRequestRef(raw string, origins text.Origins) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, origins)
	if !ok {
		if pinsAMessageBlock(raw, origins) {
			return text.Ref{}, errorf(apicode.InvalidReference, "%q pins a block of a message, which records no revisions; name the block without @v<N>", raw)
		}
		return text.Ref{}, errorf(apicode.InvalidReference, "%q is not a dispatch:// reference to an issue, document, block, ask, comment, message, component, interaction, lens, lens finding, risk, constraint, or lens kind", raw)
	}
	if _, stored := refs.TargetOf(ref); !stored {
		return text.Ref{}, errorf(apicode.InvalidReference, "%q names a %s, which the reference graph holds no node for", raw, ref.Kind)
	}
	return ref, nil
}

// parseReferencesQuery turns ?to=|?from=, ?kind=, and ?since= into an edge query addressed the
// way graph_edges stores the node (refs.TargetOf): text.TargetID for the to side (ref_key for
// artifacts; an ask's part and a comment's or message's block under its storage kind), the
// item id for the from side (the caller swaps an artifact's ref_key for its uuid). The reference
// itself is read by parseRequestRef, as the batched read reads each of its own. It returns apart
// the ?kind= values that are no edge kind of this build.
func parseReferencesQuery(r *http.Request, origins text.Origins) (refs.Query, text.Ref, []string, error) {
	values := r.URL.Query()
	query, ref, unknownKinds, err := referencesQueryFor(values.Get("to"), values.Get("from"), values.Get("kind"), origins)
	if err != nil {
		return refs.Query{}, text.Ref{}, nil, err
	}
	if since := strings.TrimSpace(values.Get("since")); since != "" {
		value, err := strconv.ParseInt(since, 10, 64)
		if err != nil || value < 0 {
			return refs.Query{}, text.Ref{}, nil, errorf(apicode.InvalidSince, "since must be an event id")
		}
		query.Since = &value
	}
	return query, ref, unknownKinds, nil
}

// referencesQueryFor is the edge query parseReferencesQuery describes, from the values a request
// gave to, from and kind (a comma list), with no since: each version of the references route
// reads its own position parameter into the query's Since (listReferencesV2 reads after).
func referencesQueryFor(to, from, kinds string, origins text.Origins) (refs.Query, text.Ref, []string, error) {
	to, from = strings.TrimSpace(to), strings.TrimSpace(from)
	if (to == "") == (from == "") {
		return refs.Query{}, text.Ref{}, nil, errorf(apicode.InvalidReference, "exactly one of to or from is required")
	}
	raw, direction := to, "in"
	if from != "" {
		raw, direction = from, "out"
	}
	ref, err := parseRequestRef(raw, origins)
	if err != nil {
		return refs.Query{}, text.Ref{}, nil, err
	}
	// The node as graph_edges stores it: an ask's part and a comment's or message's block under
	// its storage kind. Every reference parseRequestRef answers has one: it refuses a party.
	target, _ := refs.TargetOf(ref)
	query := refs.Query{Origins: origins, Direction: direction, Kind: target.Kind, ID: target.ID}
	var unknownKinds []string
	if kinds := strings.TrimSpace(kinds); kinds != "" {
		linkKinds := pmdoc.LinkKinds()
		for _, kind := range strings.Split(kinds, ",") {
			kind = strings.TrimSpace(kind)
			if !slices.Contains(model.GraphEdgeKinds, kind) && !slices.Contains(linkKinds, kind) {
				unknownKinds = append(unknownKinds, kind)
				continue
			}
			query.Kinds = append(query.Kinds, kind)
		}
	}
	// An ask's inbound `replies_to` edges are its own clarification thread, which every ask
	// surface renders inline, and its parts are each part_of it: "what references this ask" means
	// neither (refs.AskBacklinkExclusions, the exclusion the count on its card reads too). A
	// document's, a comment's or a message's blocks are each part_of it the same way; its links
	// are what its read means, so those edges are listed only when asked for by kind. A caller
	// that asks for one of those kinds explicitly still gets it — this is the default, not a
	// hidden rule.
	if len(query.Kinds) == 0 {
		switch {
		case direction == "in" && ref.Kind == "ask":
			query.ExcludeKinds = refs.AskBacklinkExclusions
		case ref.Kind == "artifact" || ref.Kind == "ask" || ref.Kind == "comment" || ref.Kind == "message":
			query.ExcludeKinds = []string{"part_of"}
		}
	}
	return query, ref, unknownKinds, nil
}

// inReferencesListRead reads the edges and drops an edge if the other end's project or file is
// unreadable. It loads document mention excerpts and any whole block text needed to draw task-form
// comments for the remaining edges, in a read transaction whose first statement sets
// jit off (inJITOffRead). Nothing of the read is parsed inside it: the excerpts' comments are
// decided once it is over (graphExcerptsHidden).
//
// JIT is off because compiling the read's statement over graph_edges (readEdgeRows) costs more
// than running it: with JIT on, which compiled 451 functions for each call, it took 136.5 ms a
// call, and with JIT off 21.6 to 27.8 ms (the root's c-read-cost). Production's
// database is Cloud SQL, which runs no JIT, so the setting makes the read on a deployment with its
// own Postgres what it is in production. Its statement over graph_edges opens with `select` and
// then refs.EdgesTag; the setting carries no tag. The read has no budget: referencesClosureBound is
// the closure's alone, and the statement of whole texts, the read's last, runs under a
// statement_timeout of its own (graphExcerptTextsTimeout). TestTheReferencesListReadRunsWithJITOff
// holds the route's read to it on a session that starts at jit = on.
func (s *server) inReferencesListRead(ctx context.Context, who model.Actor, viewer model.Viewer, query refs.Query, trees bool) (graphEdgeList, error) {
	list := graphEdgeList{edges: []refs.Edge{}}
	err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		if list.edges, err = refs.Edges(ctx, tx, who, query); err != nil {
			return err
		}
		list.edges = slices.DeleteFunc(list.edges, func(edge refs.Edge) bool { return unreadProject(viewer, edge.Node.Project) })
		if !viewerSeesEveryRow(viewer) {
			var files map[refs.ReferenceFileSource]struct{}
			for _, edge := range list.edges {
				if source := referenceFileSource(edge.Node); source.Kind != "" {
					if files == nil {
						files = make(map[refs.ReferenceFileSource]struct{})
					}
					files[source] = struct{}{}
				}
			}
			hidden, err := refs.HiddenReferenceFiles(ctx, tx, viewer, files, "")
			if err != nil {
				return err
			}
			if len(hidden) != 0 {
				list.edges = slices.DeleteFunc(list.edges, func(edge refs.Edge) bool {
					return hidden[referenceFileSource(edge.Node)]
				})
			}
		}
		if query.Direction == "in" {
			if err = documentMentionExcerpts(ctx, tx, who, query, list.edges); err != nil {
				return err
			}
		}
		if trees {
			list.texts, err = graphExcerptBlockTexts(ctx, tx, who, list.edges)
		}
		return err
	})
	return list, err
}

// documentMentionExcerpts replaces the excerpt of every mention written by a document with the
// excerpt stored when the mention was indexed (refs.RecordExcerpts), read through q: the block
// holding the mention, its id a #b-<id> jump target, and its markdown. The route reads no
// document: a mention whose excerpt the reconciliation has not stored yet, is owed a fresh one, or
// lies in no block keeps the document's name. The reconciliation serves the next stored block
// only after it records a non-null excerpt_version. During the deploy that ships migration 0092, a
// stale excerpt whose version is still set is served until the reconciliation marks it owed
// (refs.StoredExcerpts). The excerpts are read for who, so one whose document or block who may
// not see is none. Each excerpt it replaces is cut from a text the read does not hold, so it
// replaces the edge's source with none in the same call (refs.Edge.ReplaceExcerpt): the stored cut
// carries no proof of the text it was cut from, which an earlier build's reconciliation could cut
// from live text no version held (this build cuts one only from the text of the version it stamps).
func documentMentionExcerpts(ctx context.Context, q store.Queryer, who model.Actor, query refs.Query, edges []refs.Edge) error {
	stored, err := refs.StoredExcerpts(ctx, q, who, query.Kind, query.ID)
	if err != nil {
		return err
	}
	for index := range edges {
		edge := &edges[index]
		if edge.Kind != "mentions" || edge.Node.Kind != "artifact" {
			continue
		}
		if excerpt, found := stored[edge.Node.ID]; found {
			edge.ReplaceExcerpt(&excerpt, refs.ExcerptSource{})
		}
	}
	return nil
}

func (s *server) getArtifactReferences(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	artifact, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	outgoing, err := refs.Outgoing(r.Context(), s.deps.Store.Pool, who, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	referencedBy, err := refs.ReferencedBy(r.Context(), s.deps.Store.Pool, who, artifact.RefKey, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := artifactReferencesRead{
		Outgoing:     seenOutgoing(r.Context(), outgoing),
		ReferencedBy: displaymodel.ReferencedByWithTrees(seenReferencedBy(r.Context(), referencedBy)),
	}
	registerBacklinkExcerpts(answer.ReferencedBy, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, answer)
}

// referencesETag is an issue references answer's validator: a hash of the answer's own bytes.
// The trimmed answer (latestOnly) hashes one more line naming its variant ahead of them, so the
// full and trimmed answers of one issue never share an ETag, even where every member has one
// version and the two answers are the same bytes; the full answer hashes no such line, and no
// answer's bytes begin with it, as each begins with `{`. The hash is closed as the lists' are
// (listETag), with whether the caller asked for the rows' name trees, the display parser version
// and the build commit, for the reasons listETag gives: an issue with no row answers the same
// bytes to either reading.
//
// It hashes the answer rather than what the answer is made of because a member moves without
// anything this issue holds moving with it. A member is a document of another owner (no member
// is one of this issue's own documents, refs.Closure), and that owner's writes append their
// events there: a rename of the document (artifact.renamed, renameArtifactTo) changes the
// member's artifact.name, the delete of a comment whose accepted suggestion named a version
// after the comment's body renames that version (renameAcceptedVersion), and a document's
// conversion into a lens moves the member's address with no new version of it, while this
// issue's event sequence, the closure and each member's latest version stand still. A row of
// links or linked_from carries its node's name, last change and parent, and another node's new
// link to the issue adds a row, none of which moves the issue's own sequence either. A token
// over those would answer a reader holding it 304 over the old words; a token over the answer
// moves with every byte a reader is shown, and the build before, which writes neither list,
// writes other bytes for the same issue, so the two builds never share an ETag.
func (s *server) referencesETag(answer []byte, latestOnly, trees bool) string {
	hash := sha256.New()
	if latestOnly {
		_, _ = io.WriteString(hash, "versions=latest\n")
	}
	_, _ = hash.Write(answer)
	return s.listETag(hash, trees)
}

// artifactsByRefKeyStatement is loadArtifactsByRefKey's read of the documents $1 names, each
// with its delete mark and with the version rows join gives it as v, whose columns are selected
// by columns, in versionColumns' order.
func artifactsByRefKeyStatement(columns, join string) string {
	return `
		select a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.ref_key, a.slug, a.name, a.kind, a.is_primary,
		       a.created_by, a.created_at, ad.deleted_at, ad.deleted_by,
		       ` + columns + `
		from artifacts a
		` + join + `
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.ref_key = any($1)
		order by a.ref_key, v.number
	`
}

// The two reads of loadArtifactsByRefKey, built once: every version of each document, and its
// latest version alone. The latest is a lateral over artifact_versions that names each column
// versionColumns reads, its size as versionColumns computes it (versions.SizeOf), so the select
// over it reads those columns by name.
var (
	artifactsByRefKeyQuery       = artifactsByRefKeyStatement(versionColumns, `join artifact_versions v on v.artifact_id = a.id`)
	latestArtifactsByRefKeyQuery = artifactsByRefKeyStatement(
		`v.number, v.named, v.summary, v.authors, v.created_at, v.size, v.mime, v.sha256`,
		`join lateral (
			select v.number, v.named, v.summary, v.authors, v.created_at, `+versions.SizeOf("v")+` as size, v.mime, v.sha256
			from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
		) v on true`)
)

// loadArtifactsByRefKey reads the documents refKeys name, each with every version in number
// order, or with latestOnly only its latest version. A document with no version is absent. A
// document its delete marked is read with its mark (DeletedAt, DeletedBy), as its graph node
// carries it: the reference to it stands, and the mark says why its text is not shown.
func (s *server) loadArtifactsByRefKey(ctx context.Context, q queryer, refKeys []string, latestOnly bool) (map[string]*model.Artifact, error) {
	artifacts := make(map[string]*model.Artifact, len(refKeys))
	if len(refKeys) == 0 {
		return artifacts, nil
	}
	query := artifactsByRefKeyQuery
	if latestOnly {
		query = latestArtifactsByRefKeyQuery
	}
	rows, err := q.Query(ctx, query, refKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// authorsByJSON decodes each distinct author list once, and every version storing those bytes
	// shares the slice. That is safe because what this loader returns is read-only, encoded once
	// by getIssueReferences, and the memo lives for this one call only.
	authorsByJSON := map[string][]model.Actor{}
	for rows.Next() {
		var artifact model.Artifact
		var createdBy, authors, deletedBy []byte
		var deletedAt *time.Time
		var version model.Version
		if err := rows.Scan(
			&artifact.ID,
			&artifact.IssueKey,
			&artifact.Project,
			&artifact.SessionID,
			&artifact.RefKey,
			&artifact.Slug,
			&artifact.Name,
			&artifact.Kind,
			&artifact.Primary,
			&createdBy,
			&artifact.CreatedAt,
			&deletedAt,
			&deletedBy,
			&version.Number,
			&version.Named,
			&version.Summary,
			&authors,
			&version.CreatedAt,
			&version.Size,
			&version.MIME,
			&version.SHA256,
		); err != nil {
			return nil, err
		}
		current, found := artifacts[artifact.RefKey]
		if !found {
			if err := json.Unmarshal(createdBy, &artifact.CreatedBy); err != nil {
				return nil, fmt.Errorf("decode artifact author: %w", err)
			}
			var err error
			if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
				return nil, fmt.Errorf("decode the deleted mark of document %s: %w", artifact.ID, err)
			}
			current = &artifact
			artifacts[artifact.RefKey] = current
		}
		decoded, ok := authorsByJSON[string(authors)]
		if !ok {
			if err := json.Unmarshal(authors, &decoded); err != nil {
				return nil, fmt.Errorf("decode artifact version authors: %w", err)
			}
			decoded = slices.Clip(decoded)
			authorsByJSON[string(authors)] = decoded
		}
		version.Authors = decoded
		current.Versions = append(current.Versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, artifact := range artifacts {
		model.StateFileTokens(artifact.Kind, artifact.Versions)
	}
	return artifacts, nil
}
