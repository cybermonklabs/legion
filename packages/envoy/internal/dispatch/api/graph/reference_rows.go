package graph

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

var referencedByRowsList = routing.ListBounds{Default: 20, Max: 200}

var referencedByIncompleteRefusal = apicode.Refusal{Condition: apicode.ReferencedByListingIncomplete, Code: apicode.InvalidQuery}

type referencedByFilter struct {
	To       string   `query:"to" required:"true"`
	Surface  string   `query:"surface" enum:"header,details" required:"true"`
	Kind     []string `query:"kind,comma" required:"true"`
	NodeKind []string `query:"node_kind,comma" required:"true"`
}

type referencedByRowsV2Query struct {
	core.PageQuery `dispatch:"private"`
	referencedByFilter
}

type referencedByCountV2Query struct {
	referencedByFilter
}

type referencedBySourceRead struct {
	Key   string `json:"key"`
	Nodes int    `json:"nodes"`
	Rows  int    `json:"rows"`
}

type referencedByRowsV2 struct {
	Node                        GraphNodeRead            `json:"node"`
	Sources                     []referencedBySourceRead `json:"sources"`
	More                        bool                     `json:"more"`
	core.LogPage[GraphEdgeRead] `dispatch:"private"`
}

type referencedByCountV2 struct {
	Count int `json:"count"`
}

func (s *Server) listReferenceRowsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[referencedByRowsV2Query](r)
	ctx, listing, who, ok := s.referencedByListing(w, r, query.referencedByFilter)
	if !ok {
		return
	}
	trees := texttrees.Wanted(r)
	var page refs.ReferencedByPage
	list := graphEdgeList{}
	footnoted := []refs.Edge(nil)
	ctx, err := s.inReferenceSnapshot(ctx, &listing, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if page, err = refs.ReferencedByRows(ctx, tx, who, listing, query.Offset, query.Limit); err != nil || page.Node.Kind == "" {
			return err
		}
		list.edges, footnoted = page.Edges, page.Edges
		if err = list.readExcerpts(ctx, tx, who, refs.Query{Direction: "in", Kind: "issue", ID: listing.Issue}); err != nil || !trees {
			return err
		}
		if footnoted, err = footnotedEdges(ctx, tx, who, listing, page.Edges); err != nil {
			return err
		}
		list.texts, err = graphExcerptBlockTexts(ctx, tx, who, page.Edges)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if page.Node.Kind == "" {
		s.WriteHandlerError(w, r, referencedByIssueMissing(query.To))
		return
	}
	node, items, err := s.shapeGraphReads(ctx, page.Node, list, footnoted, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if items == nil {
		items = []GraphEdgeRead{}
	}
	nameEdgesAsAsked(items, query.Kind)
	answer := referencedByRowsV2{
		Node:    node,
		Sources: make([]referencedBySourceRead, len(page.Sources)),
		More:    page.More,
		LogPage: core.LogPage[GraphEdgeRead]{Items: items, Limit: query.Limit, Offset: query.Offset},
	}
	for index, source := range page.Sources {
		answer.Sources[index] = referencedBySourceRead{Key: source.Key, Nodes: source.Nodes, Rows: source.Rows}
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

var referenceSnapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func (s *Server) inReferenceSnapshot(ctx context.Context, listing *refs.ReferencedByQuery, read func(context.Context, pgx.Tx) error) (context.Context, error) {
	held := ctx
	err := graphkit.Of(s.Server).InSettingsReadWith(ctx, referenceSnapshot, jitOff, func(tx pgx.Tx) error {
		viewing, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		held, listing.Viewer = viewing, viewer
		s.Hooks.RunAfterReferencesViewer()
		return read(held, tx)
	})
	return held, err
}

func (s *Server) getReferenceRowCountV2(w http.ResponseWriter, r *http.Request) {
	filter := core.V2Query[referencedByCountV2Query](r).referencedByFilter
	ctx, listing, who, ok := s.referencedByListing(w, r, filter)
	if !ok {
		return
	}
	found, count := false, 0
	_, err := s.inReferenceSnapshot(ctx, &listing, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stop := core.AuthTimeOf(ctx).Span()
		found, err = refs.ReferencedByIssueReadable(ctx, tx, who, listing)
		stop()
		if err != nil || !found {
			return err
		}
		count, err = refs.ReferencedByCount(ctx, tx, who, listing)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found {
		s.WriteHandlerError(w, r, referencedByIssueMissing(filter.To))
		return
	}
	routing.WriteJSON(w, http.StatusOK, referencedByCountV2{Count: count})
}

func (s *Server) referencedByListing(w http.ResponseWriter, r *http.Request, filter referencedByFilter) (context.Context, refs.ReferencedByQuery, model.Actor, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return nil, refs.ReferencedByQuery{}, model.Actor{}, false
	}
	if credential := actor.Credential; credential != nil && credential.Session != "" {
		if named := core.RequestSession(r); named != "" && named != credential.Session {
			s.WriteHandlerError(w, r, core.AnotherSessionError())
			return nil, refs.ReferencedByQuery{}, model.Actor{}, false
		}
	}
	listing, err := referencedByListingOf(filter, s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, refs.ReferencedByQuery{}, model.Actor{}, false
	}
	return core.RequestWithViewer(r, actor).Context(), listing, actor, true
}

func referencedByIssueMissing(to string) error {
	return core.Errorf(apicode.NotFound, "no issue at %s", strings.TrimSpace(to))
}

func referencedByListingOf(filter referencedByFilter, origins text.Origins) (refs.ReferencedByQuery, error) {
	raw := strings.TrimSpace(filter.To)
	if raw == "" {
		return refs.ReferencedByQuery{}, core.Errorf(apicode.InvalidReference, "to is required: the dispatch:// reference of an issue")
	}
	ref, err := graphkit.ParseRequestRef(raw, origins)
	if err != nil {
		return refs.ReferencedByQuery{}, err
	}
	if ref.Kind != "issue" {
		return refs.ReferencedByQuery{}, core.Errorf(apicode.InvalidReference, "%q names a %s; to names an issue, whose Referenced by list this reads", raw, ref.Kind)
	}
	if filter.Surface == "" {
		return refs.ReferencedByQuery{}, core.Errorf(apicode.InvalidQuery, "surface is required: header or details")
	}
	edgeKinds, named := refs.ReferencedByEdgeKinds(edgeKindsToRead(filter.Kind))
	if !named {
		return refs.ReferencedByQuery{}, core.Errorf(apicode.InvalidQuery, "kind is required: the edge kinds the page draws")
	}
	nodeKinds, named := refs.ReferencedByNodeKinds(filter.NodeKind)
	if !named {
		return refs.ReferencedByQuery{}, core.Errorf(apicode.InvalidQuery, "node_kind is required: the citing node kinds the page draws")
	}
	target, _ := refs.TargetOf(ref)
	return refs.ReferencedByQuery{
		Origins: origins, Issue: target.ID, Surface: refs.ReferencedBySurface(filter.Surface),
		EdgeKinds: edgeKinds, NodeKinds: nodeKinds,
	}, nil
}

func footnotedEdges(ctx context.Context, q refs.BatchQueryer, who model.Actor, listing refs.ReferencedByQuery, edges []refs.Edge) ([]refs.Edge, error) {
	if !slices.ContainsFunc(edges, func(edge refs.Edge) bool { _, calls := refs.FootnotedDocumentBlock(edge.GraphEdge); return calls }) {
		return edges, nil
	}
	documents, err := refs.ReferencedByFootnoteDocuments(ctx, q, who, listing, graphkit.FootnoteDocumentsMax)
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
