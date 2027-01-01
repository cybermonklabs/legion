package documents

import (
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ArtifactsV2 is a page of a list of artifacts, how many the whole list holds, and where its next page is.
type ArtifactsV2 struct {
	Items []documentkit.ArtifactV2 `json:"items"`
	Total int                      `json:"total"`
	Next  *string                  `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0."`
}

var artifactsByCreation = keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "artifacts.created_at", Type: keyset.Time}, {SQL: "artifacts.id", Type: keyset.UUID},
}}

var artifactListOrders = []keyset.Order{artifactsByCreation}

func placeOfArtifact(artifact model.Artifact) keyset.Place {
	return keyset.Place{keyset.IntegerValue(artifact.CreatedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(artifact.ID))}
}

type artifactListPage struct {
	routing.ListQuery `dispatch:"private"`
	Sort              core.QuerySort `query:"sort" enum:"created_at" default:"created_at"`
}

type artifactListInclude struct {
	Include []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type issueListedArtifactsQuery struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	artifactListPage    `dispatch:"private"`
	Slug                string `query:"slug"`
	IncludeDeleted      bool   `query:"include_deleted"`
}

type projectListedArtifactsQuery struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	artifactListPage    `dispatch:"private"`
	Issue               QueryFilter[string] `query:"issue" enum:"none"`
	IssueSpecs          bool                `query:"issue_specs" default:"true"`
	Slug                string              `query:"slug"`
	Reference           *string             `query:"reference"`
	IncludeDeleted      bool                `query:"include_deleted"`
}

type agentListedArtifactsQuery struct {
	core.AsOfQuery   `dispatch:"private"`
	artifactListPage `dispatch:"private"`
	Slug             string `query:"slug"`
}

type namedArtifactsQuery struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	artifactListPage    `dispatch:"private"`
	IDs                 []string `query:"ids,comma"`
	IncludeDeleted      bool     `query:"include_deleted"`
}

func (s *Server) listArtifactsOfIssue(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueListedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, sort: query.Sort, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug}
	if list, ok := s.issueArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func (s *Server) listArtifactsOfProject(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectListedArtifactsQuery](r)
	filters := artifactFilters{
		page: core.PageQuery{Limit: query.Limit}, sort: query.Sort, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug,
		reference: query.Reference, issue: query.Issue, noIssueSpecs: !query.IssueSpecs,
	}
	if list, ok := s.projectArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func (s *Server) listArtifactsOfAgent(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentListedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, sort: query.Sort, slug: query.Slug}
	if list, ok := s.agentArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

const namedArtifactsMax = 256

func (s *Server) listArtifactsNamed(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[namedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, sort: query.Sort, include: query.Include, includeDeleted: query.IncludeDeleted}
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include)) {
		return
	}
	ids, err := namedArtifactIDs(query.IDs)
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

func namedArtifactIDs(named []string) ([]string, error) {
	if slices.Contains(named, "") {
		return nil, core.InputErrorf("ids", apicode.InvalidQuery, "ids holds an empty id: it takes the ids of artifacts, with a comma between two")
	}
	if len(named) > namedArtifactsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ids", len(named), namedArtifactsMax)
	}
	ids := make([]string, 0, len(named))
	for _, name := range named {
		if id, err := core.ParseArtifactID(name); err == nil && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *Server) answerArtifacts(w http.ResponseWriter, r *http.Request, list ArtifactList, filters artifactFilters) {
	list.page = core.V2Page(r)
	list.order, _ = core.OrderNamed(artifactListOrders, filters.sort)
	if answer, ok := s.listedArtifacts(w, r, list, filters.page, filters.include); ok {
		core.WriteJSON(w, http.StatusOK, answer)
	}
}
