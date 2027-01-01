package issues

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issue-templates", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Read:  core.ReadNoHistory,
		Description: "List the texts that people saved as templates for new issues, by id: each template's id, title, text " +
			"and project. project=<key>, repeatable, keeps the templates of those projects. A template of a project that the " +
			"caller does not see is left out of items and of total. limit 0 to 200 (default 50) and offset; limit=0 answers " +
			"total alone.",
		Handler:  (&Server{Server: s}).listIssueTemplates,
		Resource: "issue-templates", Kind: routing.KindCollection, Key: "{id}",
		CrossProject: true,
		Query:        issueTemplatesQuery{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[issueTemplate]{}},
		List:         routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Refusals:     core.ListRefusals(),
		RefusalForm:  routing.RefusalProblem,
	}
})

type issueTemplatesQuery struct {
	core.PageQuery `dispatch:"private"`
	Project        []string `query:"project"`
}

type issueTemplate struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Text    string `json:"text"`
	Project string `json:"project"`
}

var issueTemplates = []issueTemplate{
	{ID: "bug-report", Title: "Bug report", Text: "What happened, and what did you expect?", Project: "CORE"},
	{ID: "incident", Title: "Incident", Text: "When did it start, and who is affected?", Project: "INFRA"},
}

func (s *Server) listIssueTemplates(w http.ResponseWriter, r *http.Request) {
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[issueTemplatesQuery](r)
	var listed []issueTemplate
	for _, template := range issueTemplates {
		if (access.SeesEveryRow(viewer) || viewer.Reads(template.Project)) &&
			(len(query.Project) == 0 || slices.Contains(query.Project, template.Project)) {
			listed = append(listed, template)
		}
	}
	if query.Limit == 0 {
		routing.WriteJSON(w, http.StatusOK, core.NewPage[issueTemplate](nil, len(listed), query.PageQuery))
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(listed, query.PageQuery))
}
