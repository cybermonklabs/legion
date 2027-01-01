package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type documentsCommonQuery struct {
	Limit          int      `query:"limit"`
	Slug           string   `query:"slug"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type documentsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Issue          string   `query:"issue"`
	Project        string   `query:"project"`
	Agent          string   `query:"agent"`
	IDs            []string `query:"ids,comma"`
	IssueSpecs     bool     `query:"issue_specs"`
	Reference      string   `query:"reference"`
	documentsCommonQuery
}

type issueDocumentsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	documentsCommonQuery
}

type projectDocumentsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	Issue          string `query:"issue" enum:"none"`
	IssueSpecs     bool   `query:"issue_specs"`
	Reference      string `query:"reference"`
	documentsCommonQuery
}

type agentDocumentsQuery struct {
	Limit int    `query:"limit"`
	Slug  string `query:"slug"`
}

type namedDocumentsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	IDs            []string `query:"ids,comma"`
	Limit          int      `query:"limit"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type documentsListV2 struct {
	Items []documentkit.ArtifactV2 `json:"items"`
	Total int                      `json:"total"`
}

var documentsBy = core.CaseChoice{
	Fields: []string{"issue", "project", "agent", "ids"}, Names: []string{"issue", "project", "agent", "ids"},
	Pick: func(r *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
		if sent.Has("issue") && sent.Text("issue") == "none" {
			if sent.Has("project") && !sent.Has("agent") && !sent.Has("ids") {
				return "project", nil
			}
			return "", sent.Refuse("issue", "issue=none goes with project= alone")
		}
		return core.CaseBySent("issue", "project", "agent", "ids").Pick(r, sent, viewer)
	},
}

var documentsAbsent = slices.Concat(asof.DocumentFields("/items/*"), asof.BlockFields("/items/*/blocks/*"))

func documentsEntry(pattern string, sight core.SightClassForAPI, read core.ReadEntry, absent []asof.AbsentField, query any) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: pattern, Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: sight, Read: read, Description: "List documents.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]any{"pattern": r.Pattern, "query": r.URL.RawQuery, "key": r.PathValue("key"), "session": r.PathValue("session_id")})
		},
		Resource: "documents", Kind: core.KindCollectionForAPI, Key: "{id}", Query: query,
		Shape: core.RouteShape{Status: http.StatusOK, Response: documentsListV2{}}, RefusalForm: core.RefusalProblem,
		AbsentFields: absent,
	}
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	read := core.AnswersAtACut(ArtifactIncludeRead, "As the lists of today.")
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts", Versions: core.OnlyV2ForAPI, Description: "List documents.",
		Resource: "documents", Kind: core.KindCollectionForAPI, Key: "{id}", Query: documentsV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: documentsListV2{}}, RefusalForm: core.RefusalProblem,
		By: documentsBy,
		Cases: core.Cases{
			"issue":   {Entry: documentsEntry("/issues/{key}/artifacts", core.SightPathForAPI, read, documentsAbsent, issueDocumentsQuery{}), Path: map[string]string{"key": "issue"}},
			"project": {Entry: documentsEntry("/projects/{key}/artifacts", core.SightPathForAPI, read, documentsAbsent, projectDocumentsQuery{}), Path: map[string]string{"key": "project"}},
			"agent":   {Entry: documentsEntry("/agents/{session_id}/artifacts", core.SightOpenOnlyForAPI, core.ReadNoHistory, nil, agentDocumentsQuery{}), Path: map[string]string{"session_id": "agent"}},
			"ids":     {Entry: documentsEntry("/artifacts", core.SightFilteredForAPI, read, documentsAbsent, namedDocumentsQuery{})},
		},
	}
})
