package documents

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type artifactListV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	Slug           string   `query:"slug"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type projectArtifactsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	Issue          routing.QueryFilter[string] `query:"issue"`
	Slug           string                      `query:"slug"`
	Reference      *string                     `query:"reference"`
	IncludeDeleted bool                        `query:"include_deleted"`
	Include        []string                    `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type agentArtifactsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Slug           string            `query:"slug"`
	Sort           routing.QuerySort `query:"sort" enum:"created_at" default:"created_at"`
}

var agentArtifactListAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "slug"}, Absent: true, Scopes: routing.Scopes{model.ScopePerson},
}

type artifactFilters struct {
	page           core.PageQuery
	include        []string
	includeDeleted bool
	slug           string
	reference      *string
	issue          QueryFilter[string]
	noIssueSpecs   bool
}

func (filters artifactFilters) note(ctx context.Context) {
	var shape core.ReadShape
	shape.List("include", filters.include)
	shape.Flag("include_deleted", filters.includeDeleted)
	shape.Given("issue", filters.issue.Set)
	shape.Given("reference", filters.reference != nil)
	shape.Given("slug", filters.slug != "")
	shape.Page(filters.page)
	core.NoteReadShape(ctx, shape)
}

func (s *Server) listAgentArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentArtifactsV2Query](r)
	filters := artifactFilters{page: query.PageQuery, slug: query.Slug}
	if list, ok := s.agentArtifacts(w, r, filters); ok {
		list.Sort(query.Sort)
		s.AnswerArtifactList(w, r, list, filters.page, nil)
	}
}

func (s *Server) agentArtifacts(w http.ResponseWriter, r *http.Request, filters artifactFilters) (ArtifactList, bool) {
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListWithoutSlugAtCut(r.Context(), filters.slug)) {
		return ArtifactList{}, false
	}
	if filters.slug == "" {
		if _, ok := s.ActingPersonWithCredential(w, r); !ok {
			return ArtifactList{}, false
		}
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ArtifactList{}, false
	}
	return artifactsOfAgent(session, filters), true
}

func artifactsOfAgent(session string, filters artifactFilters) ArtifactList {
	list := ArtifactList{owner: routing.ProjectPathSession, named: ownerID(session)}
	list.Where("session_id = " + list.Argument(session))
	if filters.slug != "" {
		list.Where("slug = " + list.Argument(filters.slug))
	}
	return list
}

func refuseListWithoutSlugAtCut(ctx context.Context, slug string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut || slug != "" {
		return nil
	}
	return apicode.Refuse(apicode.AsOfNotServed,
		"a list with no slug: a conversation's files are read one at a time at a past time; send the request with slug=<slug>")
}

func refuseListTextAtCut(ctx context.Context, include []string) error {
	return apiform.RefuseFormAtCut(ctx, slices.Contains(include, "text"), "include=text",
		"a list at a past time answers no document's text, and GET /api/v2/artifacts/{id} answers one document's")
}

func (s *Server) listIssueArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[artifactListV2Query](r)
	filters := artifactFilters{page: query.PageQuery, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug}
	if list, ok := s.issueArtifacts(w, r, filters); ok {
		s.AnswerArtifactList(w, r, list, filters.page, filters.include)
	}
}

func (s *Server) issueArtifacts(w http.ResponseWriter, r *http.Request, filters artifactFilters) (ArtifactList, bool) {
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include)) {
		return ArtifactList{}, false
	}
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return ArtifactList{}, false
	}
	return artifactsOfIssue(r.Context(), key, filters), true
}

func artifactsOfIssue(ctx context.Context, key string, filters artifactFilters) ArtifactList {
	list := ArtifactList{owner: routing.ProjectPathIssue, named: ownerID(key)}
	list.Where("issue_key = " + list.Argument(key))
	if core.JudgeCalls(ctx) {
		list.Where("slug = " + list.Argument(filters.slug))
	}
	list.BySlugOrStanding(filters.slug)
	if !filters.includeDeleted {
		list.Live()
	}
	return list
}

func (s *Server) listProjectArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectArtifactsV2Query](r)
	filters := artifactFilters{
		page: query.PageQuery, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug,
		reference: query.Reference, issue: query.Issue, noIssueSpecs: true,
	}
	if list, ok := s.projectArtifacts(w, r, filters); ok {
		s.AnswerArtifactList(w, r, list, filters.page, filters.include)
	}
}

func (s *Server) projectArtifacts(w http.ResponseWriter, r *http.Request, filters artifactFilters) (ArtifactList, bool) {
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include),
		apiform.RefuseFormAtCut(r.Context(), filters.issue.Set && !filters.issue.None, "issue=<key>",
			"a project's list at a past time keeps no one issue's documents, and GET /api/v2/issues/{key}/artifacts lists them"),
		refuseListReferenceAtCut(r.Context(), filters.reference)) {
		return ArtifactList{}, false
	}
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return ArtifactList{}, false
	}
	return artifactsOfProject(key, filters), true
}

func refuseListReferenceAtCut(ctx context.Context, reference *string) error {
	return apiform.RefuseFormAtCut(ctx, reference != nil, "reference",
		"a project's list at a past time looks no reference up, and slug finds a document by its slug or its file name")
}

func artifactsOfProject(key string, filters artifactFilters) ArtifactList {
	list := ArtifactList{owner: routing.ProjectPathProject, named: ownerID(key)}
	list.Where("project_key = " + list.Argument(key))
	if filters.noIssueSpecs {
		list.Where("not is_primary")
	}
	switch {
	case filters.issue.None:
		list.Where("issue_key is null")
		list.Where("session_id is null")
	case filters.issue.Set:
		list.Where("issue_key = " + list.Argument(filters.issue.Value))
	}
	if filters.reference == nil {
		list.BySlugOrStanding(filters.slug)
	} else {
		list.Standing()
		placeholder := list.Argument(*filters.reference)
		list.Where("(id::text = " + placeholder + " or slug = " + placeholder + " or name = " + placeholder + ")")
		if filters.slug != "" {
			list.BySlugOrStanding(filters.slug)
		}
	}
	if !filters.includeDeleted {
		list.Live()
	}
	return list
}

func artifactsNamed(ids []string, filters artifactFilters) ArtifactList {
	var list ArtifactList
	list.Where("id = any(" + list.Argument(ids) + "::uuid[])")
	if !filters.includeDeleted {
		list.Live()
	}
	return list
}

func namedArtifactIDs(named []string) ([]string, error) {
	if len(named) > artifacts.IDsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ids", len(named), artifacts.IDsMax)
	}
	ids := make([]string, 0, len(named))
	for _, name := range named {
		if id, err := core.ParseArtifactID(name); err == nil && len(name) == len(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

type ownerID string

func (id ownerID) PathValue(string) string { return string(id) }

type ArtifactList struct {
	owner      routing.ProjectPath
	named      ownerID
	conditions []string
	arguments  []any
	sort       routing.QuerySort
}

func (list *ArtifactList) Argument(value any) string {
	list.arguments = append(list.arguments, value)
	return "$" + strconv.Itoa(len(list.arguments))
}

func (list *ArtifactList) Where(condition string) {
	list.conditions = append(list.conditions, condition)
}

func (list *ArtifactList) Sort(sort routing.QuerySort) {
	list.sort = sort
}

func (list *ArtifactList) Standing() {
	list.Where(core.StandingArtifact)
}

func (list *ArtifactList) BySlugOrStanding(slug string) {
	if slug == "" {
		list.Standing()
		return
	}
	placeholder := list.Argument(slug)
	list.Where("(slug = " + placeholder + " or (kind = 'doc' and name = " + placeholder + " and " + core.StandingArtifact + "))")
}

func (list *ArtifactList) Live() {
	list.Where("not exists (select 1 from artifact_deletions d where d.artifact_id = artifacts.id and d.deleted_at is not null)")
}

// KeepSeenBy keeps the artifacts that the access at argument sees, an expression of the statement
// that holds it in the form of access.VisibilityArgument.
func (list *ArtifactList) KeepSeenBy(argument string) {
	list.Where(access.DocumentClause("artifacts", argument))
}

func (list *ArtifactList) keepSeen(ctx context.Context, q core.Queryer, viewer model.Viewer) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	if list.owner == routing.ProjectPathNone {
		list.KeepSeenBy(list.Argument(access.VisibilityArgument(viewer)))
		return nil
	}
	found, sees, err := core.ReadSightRow(asof.WithoutCut(ctx), q, list.owner, list.named, viewer)
	if err != nil || found && sees {
		return err
	}
	if list.owner == routing.ProjectPathSession {
		list.Where("false")
		return nil
	}
	missing := core.SightRows[list.owner]
	return core.Errorf(missing.Code, "%s not found", missing.Noun)
}

func (s *Server) AnswerArtifactList(w http.ResponseWriter, r *http.Request, list ArtifactList, query core.PageQuery, include []string) {
	order := artifacts.ByCreation
	if list.sort.Descending {
		order = order.Reversed()
	}
	listed, err := s.listedArtifacts(r.Context(), r.Header, list, artifactWindow{
		order: order.Terms(), fetch: query.Limit, offset: query.Offset,
		behind: func(int) (string, []any) { return "true", nil },
		cut:    func(rows []model.Artifact) ([]model.Artifact, *string) { return rows, nil },
	}, include)
	if err != nil {
		s.WriteArtifactRowsError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(listed.Items, listed.Total, query))
}

type artifactWindow struct {
	order         string
	behind        func(first int) (condition string, arguments []any)
	fetch, offset int
	cut           func(rows []model.Artifact) (page []model.Artifact, next *string)
}

func (s *Server) listedArtifacts(ctx context.Context, header http.Header, list ArtifactList, window artifactWindow, include []string) (dispatchwire.List[documentkit.ArtifactV2], error) {
	var read artifactListRead
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		var viewer model.Viewer
		if ctx, viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
			return err
		}
		if err = list.keepSeen(ctx, tx, viewer); err != nil {
			return err
		}
		read, err = list.read(ctx, tx, window)
		return err
	})
	if err != nil {
		return dispatchwire.List[documentkit.ArtifactV2]{}, err
	}
	items, err := documentkit.Of(s.Server).ArtifactRowsV2(ctx, header, read.artifacts, read.heads, ArtifactIncludeOf(include), asof.ElementsOf("/items"))
	return dispatchwire.List[documentkit.ArtifactV2]{Items: items, Total: read.total, Next: read.next}, err
}

type artifactListRead struct {
	artifacts []model.Artifact
	heads     map[string]documentkit.ArtifactHead
	total     int
	next      *string
}

func (list ArtifactList) selection() string {
	return `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where ` + strings.Join(list.conditions, " and ")
}

func (list ArtifactList) read(ctx context.Context, q core.Queryer, window artifactWindow) (artifactListRead, error) {
	var read artifactListRead
	if err := q.QueryRow(ctx, `select count(*) from artifacts where `+strings.Join(list.conditions, " and "), list.arguments...).Scan(&read.total); err != nil {
		return artifactListRead{}, fmt.Errorf("count the artifacts: %w", err)
	}
	if window.fetch == 0 {
		return read, nil
	}
	behind, place := window.behind(len(list.arguments) + 1)
	list.arguments = append(list.arguments, place...)
	limit, skipped := list.Argument(window.fetch), list.Argument(window.offset)
	rows, err := q.Query(ctx, list.selection()+` and `+behind+`
		order by `+window.order+` limit `+limit+` offset `+skipped, list.arguments...)
	if err != nil {
		return artifactListRead{}, fmt.Errorf("read the artifacts: %w", err)
	}
	found, err := documentkit.CollectArtifacts(rows)
	if err != nil {
		return artifactListRead{}, err
	}
	read.artifacts, read.next = window.cut(found)
	read.heads, err = LoadArtifactHeads(ctx, q, documentkit.ArtifactPointers(read.artifacts))
	return read, err
}
