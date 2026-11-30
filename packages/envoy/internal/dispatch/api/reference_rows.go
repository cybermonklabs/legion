package api

// reference_rows.go is an issue's Referenced by list read one page at a time, as one surface of the
// dashboard draws it (refs.ReferencedByRows): GET /api/v2/reference-rows, a page of the surface's
// rows, and GET /api/v2/reference-row-count, how many rows the surface's list holds, each served at
// /api/v1 too. The whole read, GET /api/v1/references?to=<the issue>, answers every link of the
// issue at once, which on an issue of 8,000 links took seconds; a page reads, resolves and shapes
// its own rows, each exactly as the whole read shapes it.

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// referencedByRowsList is GET /api/v2/reference-rows' limit: a request that names none reads the
// 20 rows the dashboard draws at a time.
var referencedByRowsList = listBounds{Default: 20, Max: 200}

// referencedByFilter is the list both routes read: the issue, the surface that draws its list,
// and the kinds the page draws (refs.ReferencedByQuery).
type referencedByFilter struct {
	// To is the dispatch:// reference of the issue whose list is read.
	To string `query:"to"`
	// Surface is the surface that draws the list: header, today's issue page, or details, the
	// new page's Details → References, which leaves out the issue's own conversation.
	Surface string `query:"surface" enum:"header,details"`
	// Kind is the edge kinds the page draws and NodeKind the citing node kinds it draws: an edge
	// of any other kind is no row. Each is required.
	Kind     []string `query:"kind,comma"`
	NodeKind []string `query:"node_kind,comma"`
}

// referencedByRowsV2Query is GET /api/v2/reference-rows' query: the list and the page of it.
type referencedByRowsV2Query struct {
	pageQuery
	referencedByFilter
}

// referencedByCountV2Query is GET /api/v2/reference-row-count's query: the list.
type referencedByCountV2Query struct {
	referencedByFilter
}

// referencedBySourceRead is a source a page holds rows of (refs.ReferencedBySource): its key, by
// the dashboard's grouping, and how many distinct citing nodes all of its listed rows name, the
// page's and the rest, which decides whether the dashboard links the source or each of its rows.
type referencedBySourceRead struct {
	Key   string `json:"key"`
	Nodes int    `json:"nodes"`
}

// referencedByRowsV2 is the body GET /api/v2/reference-rows answers: the page of the surface's rows,
// each as GET /api/v1/references answers it (graphEdgeRead), its total null, beside the issue's
// node as GET /api/v2/references answers it, the sources the page holds rows of, in the order of
// their first row on it, and whether the surface's list holds a row after the page.
type referencedByRowsV2 struct {
	Node    graphNodeRead            `json:"node"`
	Sources []referencedBySourceRead `json:"sources"`
	More    bool                     `json:"more"`
	logPage[graphEdgeRead]
}

// referencedByCountV2 is the body GET /api/v2/reference-row-count answers: how many rows the
// surface's list holds, which is the rows its pages hold joined.
type referencedByCountV2 struct {
	Count int `json:"count"`
}

// listReferenceRowsV2 answers GET /api/v2/reference-rows (and its /api/v1 path): the page
// refs.ReferencedByRows reads, shaped as readReferences shapes the whole read. Each document's own
// mention carries the excerpt its index stored (documentMentionExcerpts), and for a caller that
// sent Dispatch-Trees: 1 each excerpt carries its tree with the footnotes the whole read gives it
// (pageFootnoteEdges) and the node its own (readGraphPrefixes, graphNodeRead.shape), so each row is
// the bytes the same edge is in the whole read's answer. documentMentionExcerpts reads the stored
// excerpt of every document that mentions the issue, 63 ms of the whole read of the issue with the
// most links on production, and sets one only on a document's own mention, so a page that holds
// none does not read them.
func (s *server) listReferenceRowsV2(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	who := actor.Recorded()
	query := v2Query[referencedByRowsV2Query](r)
	listing, node, ok := s.referencedByListing(w, r, who, query.referencedByFilter)
	if !ok {
		return
	}
	ctx := r.Context()
	page, err := refs.ReferencedByRows(ctx, s.deps.Store.Pool, who, listing, query.Offset, query.Limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if slices.ContainsFunc(page.Edges, func(edge model.GraphEdge) bool { return edge.Kind == "mentions" && edge.Node.Kind == "artifact" }) {
		edgeQuery := refs.Query{Origins: s.deps.Origins, Direction: "in", Kind: "issue", ID: listing.Issue}
		if err := s.documentMentionExcerpts(ctx, who, edgeQuery, page.Edges); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	trees := wantsDisplayTrees(r)
	prefixes, err := s.readGraphPrefixes(ctx, node, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	held, err := s.pageFootnoteEdges(ctx, who, listing, page.Edges, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	footnotes := s.readGraphFootnotes(ctx, node, held, trees, &prefixes)
	reader := s.readDisplayTrees(ctx, trees)
	answer := referencedByRowsV2{
		Node:    graphNodeRead{GraphNode: node},
		Sources: make([]referencedBySourceRead, len(page.Sources)),
		More:    page.More,
		logPage: logPage[graphEdgeRead]{Items: graphEdgeReads(page.Edges, trees, footnotes.excerpts), Limit: query.Limit, Offset: query.Offset},
	}
	for index, source := range page.Sources {
		answer.Sources[index] = referencedBySourceRead{Key: source.Key, Nodes: source.Nodes}
	}
	answer.Node.shape(reader, footnotes, prefixes)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

// getReferenceRowCountV2 answers GET /api/v2/reference-row-count (and its /api/v1 path): how many
// rows the surface's list holds (refs.ReferencedByCount), in one statement that counts them from
// each link's ids with every check the pages make, and reads no node.
func (s *server) getReferenceRowCountV2(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	who := actor.Recorded()
	listing, _, ok := s.referencedByListing(w, r, who, v2Query[referencedByCountV2Query](r).referencedByFilter)
	if !ok {
		return
	}
	count, err := refs.ReferencedByCount(r.Context(), s.deps.Store.Pool, who, listing)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, referencedByCountV2{Count: count})
}

// referencedByListing is the list filter names (referencedByListingOf), and the node of its issue
// as GET /api/v2/references reads the node whose backlinks it lists (readReferences): refs.Node for
// who, and 404 NOT_FOUND for an issue that does not exist or who may not see. It writes a refusal
// itself and answers false.
func (s *server) referencedByListing(w http.ResponseWriter, r *http.Request, who model.Actor, filter referencedByFilter) (refs.ReferencedByQuery, model.GraphNode, bool) {
	listing, err := referencedByListingOf(filter, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return refs.ReferencedByQuery{}, model.GraphNode{}, false
	}
	node, found, err := refs.Node(r.Context(), s.deps.Store.Pool, who, "issue", listing.Issue, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return refs.ReferencedByQuery{}, model.GraphNode{}, false
	}
	if !found {
		s.writeHandlerError(w, r, errorf(apicode.NotFound, "no issue at %s", listing.Issue))
		return refs.ReferencedByQuery{}, model.GraphNode{}, false
	}
	return listing, node, true
}

// referencedByListingOf is the list filter names: to, read by parseRequestRef, which refuses a
// value that is no reference 400 INVALID_REFERENCE, and refused so too for a reference to anything
// but an issue; surface, which the decoder holds to header or details, and refuses missing; and the
// edge kinds and node kinds, each trimmed as GET /api/v2/references trims its kinds and refused 400
// INVALID_QUERY where it names none. A kind this build does not know names no edge it lists, so a
// page of a newer manifest lists what this build holds of what it draws.
func referencedByListingOf(filter referencedByFilter, origins text.Origins) (refs.ReferencedByQuery, error) {
	raw := strings.TrimSpace(filter.To)
	if raw == "" {
		return refs.ReferencedByQuery{}, errorf(apicode.InvalidReference, "to is required: the dispatch:// reference of an issue")
	}
	ref, err := parseRequestRef(raw, origins)
	if err != nil {
		return refs.ReferencedByQuery{}, err
	}
	if ref.Kind != "issue" {
		return refs.ReferencedByQuery{}, errorf(apicode.InvalidReference, "%q names a %s; to names an issue, whose Referenced by list this reads", raw, ref.Kind)
	}
	if filter.Surface == "" {
		return refs.ReferencedByQuery{}, errorf(apicode.InvalidQuery, "surface is required: header or details")
	}
	edgeKinds := listedKinds(filter.Kind)
	if len(edgeKinds) == 0 {
		return refs.ReferencedByQuery{}, errorf(apicode.InvalidQuery, "kind is required: the edge kinds the page draws")
	}
	nodeKinds := listedKinds(filter.NodeKind)
	if len(nodeKinds) == 0 {
		return refs.ReferencedByQuery{}, errorf(apicode.InvalidQuery, "node_kind is required: the citing node kinds the page draws")
	}
	// parseRequestRef refuses every reference TargetOf stores nothing for.
	target, _ := refs.TargetOf(ref)
	return refs.ReferencedByQuery{
		Origins: origins, Issue: target.ID, Surface: refs.ReferencedBySurface(filter.Surface),
		EdgeKinds: edgeKinds, NodeKinds: nodeKinds,
	}, nil
}

// listedKinds is the kinds values names, each trimmed, the blank left out.
func listedKinds(values []string) []string {
	kinds := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			kinds = append(kinds, value)
		}
	}
	return kinds
}

// pageFootnoteEdges is a page's edges as readGraphFootnotes is to read them, for a caller given
// trees: the whole read gives footnotes to the excerpts of the first footnoteDocumentsMax documents,
// in its order, among the excerpts cut from a document's block that call a footnote, so each edge
// whose excerpt is cut from one and calls one keeps its excerpt here only where its document is one
// of those (refs.ReferencedByFootnoteDocuments), and the rest are drawn from their text alone, as
// the whole read draws them. edges itself is left as it is: each row still answers its excerpt. A
// page none of whose excerpts calls a footnote, and a caller given no trees, reads no document.
func (s *server) pageFootnoteEdges(ctx context.Context, who model.Actor, listing refs.ReferencedByQuery, edges []model.GraphEdge, trees bool) ([]model.GraphEdge, error) {
	if !trees || !slices.ContainsFunc(edges, func(edge model.GraphEdge) bool { _, calls := footnotedBlock(edge); return calls }) {
		return edges, nil
	}
	documents, err := refs.ReferencedByFootnoteDocuments(ctx, s.deps.Store.Pool, who, listing, footnoteDocumentsMax)
	if err != nil {
		return nil, err
	}
	held := slices.Clone(edges)
	for index := range held {
		if block, calls := footnotedBlock(held[index]); calls && !slices.Contains(documents, block.ArtifactID) {
			held[index].Excerpt = nil
		}
	}
	return held, nil
}

// footnotedBlock is the document's block edge's excerpt is cut from (graphDocumentBlock), where
// that excerpt calls a footnote: a text readGraphFootnotes reads its document for.
func footnotedBlock(edge model.GraphEdge) (refs.DocumentBlock, bool) {
	if edge.Excerpt == nil || !strings.Contains(edge.Excerpt.Text, "[^") {
		return refs.DocumentBlock{}, false
	}
	return graphDocumentBlock(edge.Node, edge.Excerpt.BlockID)
}
