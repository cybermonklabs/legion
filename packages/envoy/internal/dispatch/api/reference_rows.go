package api

// reference_rows.go is an issue's Referenced by list read one page at a time, as one surface of the
// dashboard draws it (refs.ReferencedByRows): GET /api/v2/reference-rows, a page of the surface's
// rows, and GET /api/v2/reference-row-count, how many rows the surface's list holds, each served at
// /api/v1 too. The whole read, GET /api/v1/references?to=<the issue>, answers every link of the
// issue at once, which on an issue of thousands of links takes seconds; a page reads, resolves and
// shapes its own rows, each exactly as the whole read shapes it. Both reads hold the rows to the
// projects and items the caller may read (refs.ReferencedByQuery.Viewer), and answer an issue of a
// project the caller may not read as one that does not exist.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// referencedByRowsList is GET /api/v2/reference-rows' limit: a request that names none reads the
// 20 rows the dashboard draws at a time.
var referencedByRowsList = listBounds{Default: 20, Max: 200}

// referencedByFilter is the list both routes read: the issue, the surface that draws its list,
// and the kinds the page draws (refs.ReferencedByQuery).
type referencedByFilter struct {
	// To is the dispatch:// reference of the issue whose list is read.
	To string `query:"to" required:"true"`
	// Surface is the surface that draws the list: header, today's issue page, or details, the
	// new page's Details, which leaves out the issue's own conversation.
	Surface string `query:"surface" enum:"header,details" required:"true"`
	// Kind is the edge kinds the page draws and NodeKind the citing node kinds it draws: an edge
	// of any other kind is no row.
	Kind     []string `query:"kind,comma" required:"true"`
	NodeKind []string `query:"node_kind,comma" required:"true"`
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
// refs.ReferencedByRows reads, shaped as readReferences shapes the whole read. The page, the
// excerpts stored on the documents' own mentions among its rows (refs.SetDocumentMentionExcerpts),
// the documents whose excerpts the whole read gives footnotes (footnotedEdges) and the whole texts
// of the blocks whose cuts may need one (graphExcerptBlockTexts) are read in one read transaction
// whose first statement sets jit off (inJITOffRead), as inReferencesListRead reads the whole list,
// and nothing is parsed inside it. The page reads the issue's node before any of its list, so an
// issue of a project the caller may not read is answered 404 having read no link. For a caller
// that sent Dispatch-Trees: 1 each excerpt then carries its tree with the footnotes the whole read
// gives it (readGraphFootnotes) and without the task-form comments the whole read hides
// (graphExcerptsHidden), so each row is the bytes the same edge is in the whole read's answer.
func (s *server) listReferenceRowsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[referencedByRowsV2Query](r)
	listing, who, ok := s.referencedByListing(w, r, query.referencedByFilter)
	if !ok {
		return
	}
	ctx := r.Context()
	trees := wantsDisplayTrees(r)
	var page refs.ReferencedByPage
	list := graphEdgeList{}
	footnoted := []refs.Edge(nil)
	err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		if page, err = refs.ReferencedByRows(ctx, tx, who, listing, query.Offset, query.Limit); err != nil || page.Node.Kind == "" {
			return err
		}
		if err = withholdUnreadIssues(ctx, tx, who, listing.Viewer, &page); err != nil {
			return err
		}
		edges := refs.Query{Origins: listing.Origins, Direction: "in", Kind: "issue", ID: listing.Issue}
		if err = refs.SetDocumentMentionExcerpts(ctx, tx, who, edges, page.Edges); err != nil {
			return err
		}
		list.edges, footnoted = page.Edges, page.Edges
		if !trees {
			return nil
		}
		if footnoted, err = footnotedEdges(ctx, tx, who, listing, page.Edges); err != nil {
			return err
		}
		list.texts, err = graphExcerptBlockTexts(ctx, tx, who, page.Edges)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if page.Node.Kind == "" {
		s.writeHandlerError(w, r, referencedByIssueMissing(query.To))
		return
	}
	// An issue is no document's block, so its node's texts take no prefix (readGraphPrefixes).
	var prefixes graphPrefixes
	footnotes := s.readGraphFootnotes(ctx, page.Node, footnoted, trees, &prefixes)
	reader := s.readDisplayTrees(ctx, trees)
	items := graphEdgeReads(page.Edges, trees, footnotes.excerpts, s.graphExcerptsHidden(list, trees))
	if items == nil {
		items = []graphEdgeRead{}
	}
	answer := referencedByRowsV2{
		Node:    graphNodeRead{GraphNode: page.Node},
		Sources: make([]referencedBySourceRead, len(page.Sources)),
		More:    page.More,
		logPage: logPage[graphEdgeRead]{Items: items, Limit: query.Limit, Offset: query.Offset},
	}
	for index, source := range page.Sources {
		answer.Sources[index] = referencedBySourceRead{Key: source.Key, Nodes: source.Nodes}
	}
	answer.Node.shape(reader, footnotes, prefixes)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

// withholdUnreadIssues takes from the page's nodes each issue they name that the caller may not
// read: an issue's parent, which may stand in another project, and the issue a node belongs to,
// each held to its project as the gate holds an issue key (issueKeyHiddenSQL) and to its own
// reservation (refs.VisibleKind), for who and viewer. The whole read answers each such key.
func withholdUnreadIssues(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, page *refs.ReferencedByPage) error {
	nodes := []*model.GraphNode{&page.Node}
	for index := range page.Edges {
		nodes = append(nodes, &page.Edges[index].Node)
	}
	var keys []string
	for _, node := range nodes {
		if node.Parent != nil && node.Parent.Kind == "issue" {
			keys = append(keys, node.Parent.ID)
		}
		if node.IssueKey != nil {
			keys = append(keys, *node.IssueKey)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	args := []any{slices.Compact(keys), refs.VisibilityArg(who)}
	hidden := `not ` + refs.VisibleKind("issue", "k.key", "$2")
	if !viewerSeesEveryRow(viewer) {
		args = append(args, access.VisibilityArgument(viewer))
		hidden += ` or ` + issueKeyHiddenSQL("k.key", "$3")
	}
	rows, err := q.Query(ctx, `select k.key from unnest($1::text[]) k(key) where `+hidden, args...)
	if err != nil {
		return fmt.Errorf("read which issues a page of %s names the caller may not read: %w", page.Node.ID, err)
	}
	withheld, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read which issues a page of %s names the caller may not read: %w", page.Node.ID, err)
	}
	for _, node := range nodes {
		if node.Parent != nil && node.Parent.Kind == "issue" && slices.Contains(withheld, node.Parent.ID) {
			node.Parent, node.ParentVersion = nil, nil
		}
		if node.IssueKey != nil && slices.Contains(withheld, *node.IssueKey) {
			node.IssueKey = nil
		}
	}
	return nil
}

// getReferenceRowCountV2 answers GET /api/v2/reference-row-count (and its /api/v1 path): how many
// rows the surface's list holds (refs.ReferencedByCount), in one statement that counts them from
// each link's ids with every check the pages make, and reads no node of a row. The issue is read and
// tested first, on the pool, as the pages read it (refs.ReferencedByIssue), and the count in a read
// of its own, one pipeline that sets jit off as the pages' read does and plans the count
// generically.
func (s *server) getReferenceRowCountV2(w http.ResponseWriter, r *http.Request) {
	filter := v2Query[referencedByCountV2Query](r).referencedByFilter
	listing, who, ok := s.referencedByListing(w, r, filter)
	if !ok {
		return
	}
	ctx := r.Context()
	_, found, err := refs.ReferencedByIssue(ctx, s.deps.Store.Pool, who, listing)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		s.writeHandlerError(w, r, referencedByIssueMissing(filter.To))
		return
	}
	count, err := refs.ReferencedByCount(ctx, s.deps.Store.Pool, who, listing)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, referencedByCountV2{Count: count})
}

// referencedByListing is the list filter names (referencedByListingOf), read for the request's
// caller: its recorded actor, who, and the projects it reads now (requestViewer) as the list's
// Viewer. It writes a refusal itself and answers false: a credential that does not resolve before
// anything of the query is read, as optionalActor refuses it.
func (s *server) referencedByListing(w http.ResponseWriter, r *http.Request, filter referencedByFilter) (refs.ReferencedByQuery, model.Actor, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return refs.ReferencedByQuery{}, model.Actor{}, false
	}
	listing, err := referencedByListingOf(filter, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return refs.ReferencedByQuery{}, model.Actor{}, false
	}
	if listing.Viewer, err = s.requestViewer(requestWithViewer(r, actor).Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return refs.ReferencedByQuery{}, model.Actor{}, false
	}
	return listing, actor.Recorded(), true
}

// referencedByIssueMissing is the 404 of an issue the list cannot be read of, one that does not
// exist and one the caller may not read alike, naming only the reference the request sent.
func referencedByIssueMissing(to string) error {
	return errorf(apicode.NotFound, "no issue at %s", strings.TrimSpace(to))
}

// referencedByListingOf is the list filter names: to, read by parseRequestRef, which refuses a
// value that is no reference 400 INVALID_REFERENCE, and refused so too for a reference to anything
// but an issue; surface, which the decoder holds to header or details, and refuses missing; and the
// edge kinds and node kinds, each trimmed as GET /api/v2/references trims its kinds and refused 400
// INVALID_QUERY where it names none. A kind this build does not know names no edge it lists, so a
// page of a newer manifest lists what this build holds of what it draws. Its Viewer is left for
// the caller to set.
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

// footnotedEdges is a page's edges as readGraphFootnotes is to read them: the whole read gives
// footnotes to the excerpts of the first footnoteDocumentsMax documents, in its order, among the
// excerpts cut from a document's block that call a footnote, so each edge whose excerpt is cut from
// one and calls one keeps its excerpt here only where its document is one of those
// (refs.ReferencedByFootnoteDocuments, read through q for listing's viewer), and the rest are drawn
// from their text alone, as the whole read draws them. edges itself is left as it is: each row
// still answers its excerpt. A page none of whose excerpts calls a footnote reads no document.
func footnotedEdges(ctx context.Context, q store.Queryer, who model.Actor, listing refs.ReferencedByQuery, edges []refs.Edge) ([]refs.Edge, error) {
	if !slices.ContainsFunc(edges, func(edge refs.Edge) bool { _, calls := refs.FootnotedDocumentBlock(edge.GraphEdge); return calls }) {
		return edges, nil
	}
	documents, err := refs.ReferencedByFootnoteDocuments(ctx, q, who, listing, footnoteDocumentsMax)
	if err != nil {
		return nil, err
	}
	held := slices.Clone(edges)
	for index := range held {
		if block, calls := refs.FootnotedDocumentBlock(held[index].GraphEdge); calls && !slices.Contains(documents, block.ArtifactID) {
			held[index].Excerpt = nil
		}
	}
	return held, nil
}
