package graph

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var referencesV2List = routing.ListBounds{Default: 50, Max: refs.LinkedPageLinks, Counts: true}

type referencesV2Query struct {
	To             string            `query:"to"`
	From           string            `query:"from"`
	Kind           []string          `query:"kind,comma"`
	ExcludeKinds   []string          `query:"exclude_kinds,comma"`
	DependencyKind string            `query:"dependency_kind" enum:"build,runtime"`
	Sort           routing.QuerySort `query:"sort" enum:"made_at,cited_at" descending:"cited_at" default:"-made_at"`
	Limit          int               `query:"limit"`
	PageToken      *string           `query:"page_token"`
}

type issueReferencesV2Query struct {
	referencesV2Query
	ExcludeOwn bool `query:"exclude_own"`
	Within     bool `query:"within"`
}

type referencesV2 struct {
	To    *GraphNodeRead    `json:"to"`
	From  *GraphNodeRead    `json:"from"`
	Items []linkedThingRead `json:"items"`
	Total *int              `json:"total"`
	Next  *string           `json:"next"`
}

type linkedThingRead struct {
	Node     model.GraphNode          `json:"node"`
	Name     string                   `json:"name"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
	Links    []referenceLinkRead      `json:"links"`
}

type referenceLinkRead struct {
	Kind           string                     `json:"kind"`
	DependencyKind string                     `json:"dependency_kind,omitempty"`
	Node           model.GraphNode            `json:"node"`
	At             *model.GraphNode           `json:"at,omitempty"`
	Excerpt        *graphkit.GraphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt      time.Time                  `json:"created_at"`
	CreatedVersion int                        `json:"created_version,omitempty"`
	SourceSeq      *int64                     `json:"source_seq"`
}

func (s *Server) listReferencesV2(w http.ResponseWriter, r *http.Request) {
	s.listLinkedThings(w, r, issueReferencesV2Query{referencesV2Query: core.V2Query[referencesV2Query](r)})
}

func (s *Server) listReferencesIntoIssueV2(w http.ResponseWriter, r *http.Request) {
	s.listLinkedThings(w, r, core.V2Query[issueReferencesV2Query](r))
}

func (s *Server) listLinkedThings(w http.ResponseWriter, r *http.Request, query issueReferencesV2Query) {
	httpanswer.DeclareReadBound(w, referencesReadBound)
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	edges, ref, err := query.edges(s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edges.ExcludeOwn, edges.Within = query.ExcludeOwn, query.Within
	r = core.RequestWithViewer(r, actor)
	who, err := s.GraphReader(r.Context(), actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	node, edges, err := s.referencedNode(r.Context(), who, edges, ref, human)
	if err != nil {
		s.WriteHandlerError(w, r, refuseMissingReference(err, ref))
		return
	}
	trees, page := texttrees.Wanted(r), linkedPage{}
	if node.Pin != nil && node.Pin.State == "removed" {
		page.empty(query.Limit)
	} else if page, err = s.readLinkedPage(r.Context(), who, edges, query.Sort, *core.V2Page(r), trees); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, links, err := s.shapeGraphReads(page.viewed(r.Context()), node, page.list, page.list.edges, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	nameEdgesAsAsked(links, query.Kind)
	answer := page.answer(links, trees)
	if edges.Direction == "in" {
		answer.To = &read
	} else {
		answer.From = &read
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) listReferencesBetweenV2(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, referencesReadBound)
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[referencesV2Query](r)
	if err := query.refuseKinds(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edges := query.narrowed(refs.Query{})
	edges.Kinds = edgeKindsToRead(query.Kind)
	r = core.RequestWithViewer(r, caller)
	who, err := s.GraphReader(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	documents, err := s.blockLinkDocuments(r.Context(), who, [2]string{query.From, query.To}, apicode.InvalidInput, apicode.ArtifactNotFound)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	page, err := s.readLinksBetween(r.Context(), who, documents, edges, *core.V2Page(r), trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	to, links, err := s.shapeGraphReads(page.viewed(r.Context()), documents[1], page.list, page.list.edges, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	nameEdgesAsAsked(links, query.Kind)
	answer := page.answer(links, trees)
	answer.To, answer.From = &to, &GraphNodeRead{GraphNode: documents[0]}
	routing.WriteJSON(w, http.StatusOK, answer)
}

var missingNodeCodes = map[string]apicode.Code{
	graphstore.KindIssue:       apicode.IssueNotFound,
	graphstore.KindArtifact:    apicode.ArtifactNotFound,
	refs.BlockNodeKind:         apicode.BlockNotFound,
	graphstore.KindAsk:         apicode.AskNotFound,
	graphstore.KindComment:     apicode.CommentNotFound,
	graphstore.KindMessage:     apicode.CommentNotFound,
	"component":                apicode.ComponentNotFound,
	graphstore.KindInteraction: apicode.GoingRequestNotFound,
	graphstore.KindLens:        apicode.LensNotFound,
	graphstore.KindLensKind:    apicode.LensKindNotFound,
	graphstore.KindRisk:        apicode.RiskNotFound,
	graphstore.KindConstraint:  apicode.ConstraintNotFound,
	refs.ResultNodeKind:        apicode.ResultNotFound,
}

func askedReference(to, from string, kinds []string, origins text.Origins) (refs.Query, text.Ref, error) {
	if strings.TrimSpace(to) == "" && strings.TrimSpace(from) == "" {
		return refs.Query{}, text.Ref{}, core.Errorf(apicode.InvalidInput, "to and from are both missing: send a dispatch:// reference as one of them, or a document as each")
	}
	edges, ref, _, err := referencesQueryFor(to, from, kinds, origins)
	var refused *apicode.Refused
	if errors.As(err, &refused) && refused.Code == apicode.InvalidReference {
		key := "to"
		if to == "" {
			key = "from"
		}
		return refs.Query{}, text.Ref{}, core.Errorf(apicode.InvalidInput, "%s takes a dispatch:// reference: %s", key, refused.Message)
	}
	return edges, ref, err
}

func (query referencesV2Query) edges(origins text.Origins) (refs.Query, text.Ref, error) {
	if err := query.refuseKinds(); err != nil {
		return refs.Query{}, text.Ref{}, err
	}
	edges, ref, err := askedReference(query.To, query.From, query.Kind, origins)
	edges.Kinds = edgeKindsToRead(edges.Kinds)
	return query.narrowed(edges), ref, err
}

func (query issueReferencesV2Query) edges(origins text.Origins) (refs.Query, text.Ref, error) {
	unplaced := func(kind string) bool { return !slices.Contains(refs.WithinKinds, kind) }
	switch {
	case query.Within && query.DependencyKind != "":
		return refs.Query{}, text.Ref{}, core.Errorf(apicode.InvalidInput, "dependency_kind keeps links between components, and within=true reads none of them: send one of the two")
	case query.Within && (len(query.Kind) == 0 || slices.ContainsFunc(query.Kind, unplaced)):
		return refs.Query{}, text.Ref{}, core.Errorf(apicode.InvalidInput, "within=true takes kind=%s, or one of the two", strings.Join(refs.WithinKinds, ","))
	}
	return query.referencesV2Query.edges(origins)
}

func (query referencesV2Query) narrowed(edges refs.Query) refs.Query {
	edges.DependencyKind = query.DependencyKind
	if len(query.ExcludeKinds) > 0 {
		edges.ExcludeKinds = edgeKindsToRead(query.ExcludeKinds)
	}
	return edges
}

func (query referencesV2Query) refuseKinds() error {
	if len(query.Kind) > 0 && len(query.ExcludeKinds) > 0 {
		return core.Errorf(apicode.InvalidInput, "exclude_kinds leaves kinds out of all kinds, and kind names the ones to read: send one of them")
	}
	for key, kinds := range map[string][]string{"kind": query.Kind, "exclude_kinds": query.ExcludeKinds} {
		if _, unknown := knownEdgeKinds(kinds); len(unknown) > 0 {
			return core.Errorf(apicode.InvalidInput, "%s names %q, and there is no such kind of link: the kinds are %s",
				key, strings.Join(unknown, ", "), strings.Join(edgeKinds(), ", "))
		}
	}
	return nil
}

func refuseMissingReference(err error, ref text.Ref) error {
	var refused *apicode.Refused
	if errors.As(err, &refused) && refused.Code == apicode.NotFound {
		coded := *refused
		coded.Code = missingNodeCodes[ref.Kind]
		return &coded
	}
	return err
}

type linkedPage struct {
	ctx      context.Context
	total    *int
	next     *string
	things   []refs.NamedThing
	links    []int
	versions []int
	list     graphEdgeList
}

func (page *linkedPage) viewed(request context.Context) context.Context {
	if page.ctx == nil {
		return request
	}
	return page.ctx
}

func (page *linkedPage) empty(limit int) {
	if limit == 0 {
		page.total = new(0)
	}
}

func (s *Server) readLinkedPage(ctx context.Context, who model.Actor, edges refs.Query, sort routing.QuerySort, window keyset.Page, trees bool) (linkedPage, error) {
	order, _ := routing.OrderNamed(refs.LinkedOrders, sort)
	var page linkedPage
	err := s.inReferencesSnapshot(ctx, who, func(ctx context.Context, tx pgx.Tx, who model.Actor) error {
		page.ctx = ctx
		q := oneTripTx{Tx: tx, pool: s.Deps.Store.Pool}
		var things []refs.LinkedThing
		var err error
		if window.Limit > 0 && edges.Direction == "in" && edges.Kind == graphstore.KindIssue && !edges.Within {
			things, page.next, err = refs.LinkedIntoIssue(ctx, q, who, edges, window, order)
		} else if things, err = refs.LinkedThings(ctx, q, who, edges); err == nil && window.Limit > 0 {
			things, page.next = refs.LinkedPage(window, order, things)
		}
		if err != nil {
			return err
		}
		if window.Limit == 0 {
			page.total = new(len(things))
			return nil
		}
		for _, thing := range things {
			page.links = append(page.links, thing.Links())
		}
		if page.things, page.list.edges, err = refs.LoadLinkedThings(ctx, q, who, edges, things); err != nil || !trees {
			return err
		}
		page.list.texts, err = graphExcerptBlockTexts(ctx, tx, who, page.list.edges)
		return err
	})
	return page, err
}

func (s *Server) readLinksBetween(ctx context.Context, who model.Actor, documents [2]model.GraphNode, edges refs.Query, window keyset.Page, trees bool) (linkedPage, error) {
	var page linkedPage
	err := s.inReferencesSnapshot(ctx, who, func(ctx context.Context, tx pgx.Tx, who model.Actor) error {
		page.ctx = ctx
		who = who.Reader()
		links, err := refs.BlockLinkEdges(ctx, tx, who, documents[0].ID, documents[1].ID)
		if err != nil {
			return err
		}
		links = slices.DeleteFunc(links, func(link refs.BlockLinkEdge) bool {
			return len(edges.Kinds) > 0 && !slices.Contains(edges.Kinds, link.Kind) || slices.Contains(edges.ExcludeKinds, link.Kind) ||
				edges.DependencyKind != "" && link.DependencyKind != edges.DependencyKind
		})
		if window.Limit == 0 {
			page.total = new(min(len(links), 1))
			return nil
		}
		if len(links) == 0 || window.After != nil {
			return nil
		}
		from := refs.Target{Kind: graphstore.KindArtifact, ID: documents[0].ID}
		named, err := refs.TargetNodes(ctx, tx, who, []refs.Target{from}, s.Deps.Origins)
		if err != nil {
			return err
		}
		page.things, page.links = []refs.NamedThing{{Node: documents[0], Name: named[from].Name}}, []int{len(links)}
		for _, link := range links {
			page.list.edges, page.versions = append(page.list.edges, link.Edge), append(page.versions, link.CreatedVersion)
		}
		if !trees {
			return nil
		}
		page.list.texts, err = graphExcerptBlockTexts(ctx, tx, who, page.list.edges)
		return err
	})
	return page, err
}

func (s *Server) inReferencesSnapshot(ctx context.Context, who model.Actor, read func(context.Context, pgx.Tx, model.Actor) error) error {
	return graphkit.Of(s.Server).InSettingsReadWith(ctx, referenceSnapshot, jitOff, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		viewer, held := core.ViewerFrom(ctx)
		if !held {
			return core.ErrNoRequestViewer
		}
		who.Viewer = &viewer
		return read(ctx, tx, who)
	})
}

func (page linkedPage) answer(links []GraphEdgeRead, trees bool) referencesV2 {
	rows := make([]linkedThingRead, len(page.things))
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index, thing := range page.things {
			row := &rows[index]
			*row = linkedThingRead{Node: thing.Node, Name: thing.Name, Links: make([]referenceLinkRead, page.links[index])}
			for at, link := range links[:len(row.Links)] {
				row.Links[at] = referenceLinkRead{
					Kind: link.Kind, DependencyKind: link.DependencyKind, Node: link.Node, At: cmp.Or(link.Block, link.at), Excerpt: link.Excerpt,
					CreatedAt: link.CreatedAt, SourceSeq: link.SourceSeq,
				}
				if page.versions != nil {
					row.Links[at].CreatedVersion = page.versions[at]
				}
			}
			links = links[len(row.Links):]
			graphkit.RegisterGraphText(reader, thing.Node, "", &row.NameTree, thing.Name, core.BlockTreeSource{})
		}
	})
	return referencesV2{Items: rows, Total: page.total, Next: page.next}
}
