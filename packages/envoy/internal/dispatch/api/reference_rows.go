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
	"golang.org/x/sync/errgroup"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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
	To string `query:"to"`
	// Surface is the surface that draws the list: header, today's issue page, or details, the
	// new page's Details, which leaves out the issue's own conversation.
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
// refs.ReferencedByRows reads, shaped as readReferences shapes the whole read. The issue's node is
// read first, on the pool, as the count reads it, so an issue of a project the caller may not read
// is answered 404 before any of its list is read. The page, the excerpts stored on the documents'
// own mentions among its rows (refs.SetDocumentMentionExcerpts), the documents whose excerpts the
// whole read gives footnotes (footnotedEdges) and the whole texts of the blocks whose cuts may need
// one (graphExcerptBlockTexts) are then read in one read transaction whose first statement sets jit
// off (inJITOffRead), as inReferencesListRead reads the whole list, and nothing is parsed inside
// it; the node the page answers is the one that transaction reads, held to the same test. For a
// caller that sent Dispatch-Trees: 1 each excerpt then carries its tree with the footnotes the
// whole read gives it (readGraphFootnotes) and without the task-form comments the whole read hides
// (graphExcerptsHidden), so each row is the bytes the same edge is in the whole read's answer.
func (s *server) listReferenceRowsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[referencedByRowsV2Query](r)
	listing, who, ok := s.referencedByListing(w, r, query.referencedByFilter)
	if !ok {
		return
	}
	ctx := r.Context()
	node, _, err := refs.Node(ctx, s.deps.Store.Pool, who, "issue", listing.Issue, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !referencedByIssueReadable(listing, node) {
		s.writeHandlerError(w, r, referencedByIssueMissing(listing))
		return
	}
	if s.testHooks != nil && r.Header.Get("X-Diag-Explain") != "" {
		var text string
		if err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
			var err error
			text, err = refs.DiagExplain(ctx, tx, who, listing, query.Offset, query.Limit)
			return err
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(text))
		return
	}
	trees := wantsDisplayTrees(r)
	var page refs.ReferencedByPage
	list := graphEdgeList{}
	footnoted := []refs.Edge(nil)
	err = s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		if page, err = refs.ReferencedByRows(ctx, tx, who, listing, query.Offset, query.Limit); err != nil {
			return err
		}
		if !referencedByIssueReadable(listing, page.Node) {
			return nil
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
	if !referencedByIssueReadable(listing, page.Node) {
		s.writeHandlerError(w, r, referencedByIssueMissing(listing))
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

// getReferenceRowCountV2 answers GET /api/v2/reference-row-count (and its /api/v1 path): how many
// rows the surface's list holds (refs.ReferencedByCount), in one statement that counts them from
// each link's ids with every check the pages make, and reads no node of a row. The issue's node is
// read first, on the pool, as the whole read reads it, and the count in a read transaction whose
// first statement sets jit off (inJITOffRead), as the pages read theirs.
func (s *server) getReferenceRowCountV2(w http.ResponseWriter, r *http.Request) {
	listing, who, ok := s.referencedByListing(w, r, v2Query[referencedByCountV2Query](r).referencedByFilter)
	if !ok {
		return
	}
	ctx := r.Context()
	node, _, err := refs.Node(ctx, s.deps.Store.Pool, who, "issue", listing.Issue, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !referencedByIssueReadable(listing, node) {
		s.writeHandlerError(w, r, referencedByIssueMissing(listing))
		return
	}
	var count int
	if err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		count, err = refs.ReferencedByCount(ctx, tx, who, listing)
		return err
	}); err != nil {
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

// referencedByIssueReadable is whether node, the issue listing names as refs.Node read it, stands
// and is of a project listing's viewer reads: an issue of a project the caller may not read is
// answered as one that does not exist (referencedByIssueMissing).
func referencedByIssueReadable(listing refs.ReferencedByQuery, node model.GraphNode) bool {
	return node.Kind != "" && viewerReads(listing.Viewer, node.Project)
}

// referencedByIssueMissing is the 404 of an issue the list cannot be read of, the one the whole
// read answers for an issue that does not exist (readReferences).
func referencedByIssueMissing(listing refs.ReferencedByQuery) error {
	return errorf(apicode.NotFound, "no issue at %s", listing.Issue)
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

// diagSplitCount (scratch) counts the three parts at once, each in a repeatable-read transaction
// of its own on one snapshot the first exports.
func (s *server) diagSplitCount(ctx context.Context, who model.Actor, listing refs.ReferencedByQuery) (int, error) {
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	parts := []string{"block", "comment_block", "rest"}
	txs := make([]pgx.Tx, len(parts))
	defer func() {
		for _, tx := range txs {
			if tx != nil {
				_ = tx.Rollback(context.WithoutCancel(ctx))
			}
		}
	}()
	first, err := s.deps.Store.Pool.BeginTx(ctx, options)
	if err != nil {
		return 0, err
	}
	txs[0] = first
	var snapshot string
	if err := first.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot); err != nil {
		return 0, err
	}
	if _, err := first.Exec(ctx, "set local jit = off"); err != nil {
		return 0, err
	}
	group, groupCtx := errgroup.WithContext(ctx)
	counts := make([]int, len(parts))
	for index := range parts {
		group.Go(func() error {
			tx := txs[0]
			if index > 0 {
				var err error
				if tx, err = s.deps.Store.Pool.BeginTx(groupCtx, options); err != nil {
					return err
				}
				txs[index] = tx
				if _, err := tx.Exec(groupCtx, "set transaction snapshot '"+snapshot+"'"); err != nil {
					return err
				}
				if _, err := tx.Exec(groupCtx, "set local jit = off"); err != nil {
					return err
				}
			}
			var err error
			counts[index], err = refs.DiagCountPart(groupCtx, tx, who, listing, parts[index])
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return 0, err
	}
	return counts[0] + counts[1] + counts[2], nil
}
