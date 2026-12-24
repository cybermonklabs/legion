package api

import (
	"context"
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

var referencedByRowsList = listBounds{Default: 20, Max: 200}

type referencedByFilter struct {
	To       string   `query:"to" required:"true"`
	Surface  string   `query:"surface" enum:"header,details" required:"true"`
	Kind     []string `query:"kind,comma" required:"true"`
	NodeKind []string `query:"node_kind,comma" required:"true"`
}

type referencedByRowsV2Query struct {
	pageQuery
	referencedByFilter
}

type referencedByCountV2Query struct {
	referencedByFilter
}

type referencedBySourceRead struct {
	Key   string `json:"key"`
	Nodes int    `json:"nodes"`
}

type referencedByRowsV2 struct {
	Node    graphNodeRead            `json:"node"`
	Sources []referencedBySourceRead `json:"sources"`
	More    bool                     `json:"more"`
	logPage[graphEdgeRead]
}

type referencedByCountV2 struct {
	Count int `json:"count"`
}

func (s *server) listReferenceRowsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[referencedByRowsV2Query](r)
	ctx, listing, who, ok := s.referencedByListing(w, r, query.referencedByFilter)
	if !ok {
		return
	}
	trees := wantsDisplayTrees(r)
	var page refs.ReferencedByPage
	list := graphEdgeList{}
	footnoted := []refs.Edge(nil)
	ctx, err := s.inReferenceSnapshot(ctx, &listing, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if page, err = refs.ReferencedByRows(ctx, tx, who, listing, query.Offset, query.Limit); err != nil || page.Node.Kind == "" {
			return err
		}
		edges := refs.Query{Origins: listing.Origins, Direction: "in", Kind: "issue", ID: listing.Issue}
		if err = refs.SetDocumentMentionExcerpts(ctx, tx, who, edges, page.Edges); err != nil {
			return err
		}
		list.edges, footnoted = page.Edges, page.Edges
		if viewerHidesRows(ctx) {
			if list.statusCommentTexts, err = statusReferenceBlockTexts(ctx, tx, page.Edges); err != nil {
				return err
			}
		}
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
	s.projectStatusReferences(ctx, &page.Node, page.Edges, list.statusCommentTexts)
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

type referenceReadHooks struct {
	afterViewer func()
}

func (s *server) inReferenceSnapshot(ctx context.Context, listing *refs.ReferencedByQuery, read func(context.Context, pgx.Tx) error) (context.Context, error) {
	pool, err := s.readyPool()
	if err != nil {
		return ctx, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ctx, err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancelRollback()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, "set local jit = off"); err != nil {
		return ctx, err
	}
	held, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return ctx, err
	}
	listing.Viewer = viewer
	if hooks := s.referenceReadHooks; hooks != nil && hooks.afterViewer != nil {
		hooks.afterViewer()
	}
	return held, read(held, tx)
}

func (s *server) getReferenceRowCountV2(w http.ResponseWriter, r *http.Request) {
	filter := v2Query[referencedByCountV2Query](r).referencedByFilter
	ctx, listing, who, ok := s.referencedByListing(w, r, filter)
	if !ok {
		return
	}
	found, count := false, 0
	_, err := s.inReferenceSnapshot(ctx, &listing, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if _, found, err = refs.ReferencedByIssue(ctx, tx, who, listing); err != nil || !found {
			return err
		}
		count, err = refs.ReferencedByCount(ctx, tx, who, listing)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		s.writeHandlerError(w, r, referencedByIssueMissing(filter.To))
		return
	}
	WriteJSON(w, http.StatusOK, referencedByCountV2{Count: count})
}

func (s *server) referencedByListing(w http.ResponseWriter, r *http.Request, filter referencedByFilter) (context.Context, refs.ReferencedByQuery, model.Actor, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return nil, refs.ReferencedByQuery{}, model.Actor{}, false
	}
	listing, err := referencedByListingOf(filter, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, refs.ReferencedByQuery{}, model.Actor{}, false
	}
	return requestWithViewer(r, actor).Context(), listing, actor.Recorded(), true
}

func referencedByIssueMissing(to string) error {
	return errorf(apicode.NotFound, "no issue at %s", strings.TrimSpace(to))
}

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
	target, _ := refs.TargetOf(ref)
	return refs.ReferencedByQuery{
		Origins: origins, Issue: target.ID, Surface: refs.ReferencedBySurface(filter.Surface),
		EdgeKinds: edgeKinds, NodeKinds: nodeKinds,
	}, nil
}

func listedKinds(values []string) []string {
	kinds := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			kinds = append(kinds, value)
		}
	}
	return kinds
}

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
