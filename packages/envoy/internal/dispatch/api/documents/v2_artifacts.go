package documents

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ArtifactsV2 is the start of a list of artifacts, and how many the whole list holds.
type ArtifactsV2 struct {
	Items []documentkit.ArtifactV2 `json:"items"`
	Total int                      `json:"total"`
}

type artifactListInclude struct {
	Include []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type issueListedArtifactsQuery struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	Slug                string `query:"slug"`
	IncludeDeleted      bool   `query:"include_deleted"`
	Limit               int    `query:"limit"`
}

type projectListedArtifactsQuery struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	Issue               QueryFilter[string] `query:"issue" enum:"none"`
	IssueSpecs          bool                `query:"issue_specs" default:"true"`
	Slug                string              `query:"slug"`
	Reference           *string             `query:"reference"`
	IncludeDeleted      bool                `query:"include_deleted"`
	Limit               int                 `query:"limit"`
}

type agentListedArtifactsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	Slug           string `query:"slug"`
	Limit          int    `query:"limit"`
}

type namedArtifactsQuery struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	IDs                 []string `query:"ids,comma"`
	IncludeDeleted      bool     `query:"include_deleted"`
	Limit               int      `query:"limit"`
}

func (s *Server) listArtifactsOfIssue(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueListedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug}
	if list, ok := s.issueArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func (s *Server) listArtifactsOfProject(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectListedArtifactsQuery](r)
	filters := artifactFilters{
		page: core.PageQuery{Limit: query.Limit}, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug,
		reference: query.Reference, issue: query.Issue, noIssueSpecs: !query.IssueSpecs,
	}
	if list, ok := s.projectArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func (s *Server) listArtifactsOfAgent(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentListedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, slug: query.Slug}
	if list, ok := s.agentArtifacts(w, r, filters, agentNamed); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func agentNamed(r *http.Request) (string, error) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		return "", core.InputErrorf("agent", apicode.InvalidInput,
			"agent=%q is not a session id: one is not empty and holds no /, ?, #, whitespace, control character or <>\"'`[]|", r.PathValue("session_id"))
	}
	return session, nil
}

const namedArtifactsMax = 256

func (s *Server) listArtifactsNamed(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[namedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, include: query.Include, includeDeleted: query.IncludeDeleted}
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include)) {
		return
	}
	ids, err := namedArtifactIDs(query.IDs, query.Limit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list ArtifactList
	list.Where("id = any(" + list.Argument(ids) + "::uuid[])")
	if !filters.includeDeleted {
		list.Live()
	}
	s.answerArtifacts(w, r, list, filters)
}

func namedArtifactIDs(named []string, limit int) ([]string, error) {
	if slices.Contains(named, "") {
		return nil, core.InputErrorf("ids", apicode.InvalidInput, "ids holds an empty id: it takes the ids of artifacts, with a comma between two")
	}
	if len(named) > namedArtifactsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ids", len(named), namedArtifactsMax)
	}
	ids := make([]string, 0, len(named))
	for _, name := range named {
		id, err := core.ParseArtifactID(name)
		if err != nil {
			return nil, core.InputErrorf("ids", apicode.InvalidInput, "ids holds %q, which is no artifact id: it takes the ids of artifacts, with a comma and no space between two", name)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if limit > 0 && len(ids) > limit {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ids", len(ids), limit)
	}
	return ids, nil
}

func (s *Server) answerArtifacts(w http.ResponseWriter, r *http.Request, list ArtifactList, filters artifactFilters) {
	if items, total, ok := s.listedArtifacts(w, r, list, filters.page, filters.include); ok {
		routing.WriteJSON(w, http.StatusOK, ArtifactsV2{Items: items, Total: total})
	}
}

var seenContentsStatement = `
	with document_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select a.id::text from document_visibility, artifacts a
	where a.id = any($1::uuid[]) and ` + access.DocumentClause("a", "document_visibility.arg")

func (s *Server) withSeenContents(ctx context.Context, items []documentkit.ArtifactV2) ([]documentkit.ArtifactV2, error) {
	var texts []string
	for _, item := range items {
		if item.CarriesContents() {
			texts = append(texts, item.ID)
		}
	}
	if len(texts) == 0 {
		return items, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(asof.WithoutCut(ctx), seenContentsStatement, texts, credential)
	if err != nil {
		return nil, fmt.Errorf("read which listed documents the caller sees: %w", err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which listed documents the caller sees: %w", err)
	}
	return slices.DeleteFunc(items, func(item documentkit.ArtifactV2) bool {
		return slices.Contains(texts, item.ID) && !slices.Contains(seen, item.ID)
	}), nil
}
