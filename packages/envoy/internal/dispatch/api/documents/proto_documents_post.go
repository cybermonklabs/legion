package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type createDocumentV2Query struct {
	Issue       string `query:"issue"`
	Project     string `query:"project"`
	Agent       string `query:"agent"`
	DryRun      bool   `query:"dry_run"`
	NewDocument bool   `query:"new_document"`
}

type documentDryRunQuery struct {
	NewDocument bool `query:"new_document"`
}

type documentDryRunV2 struct {
	Markdown string `json:"markdown"`
}

func documentDryRunEntry(pattern string, sight core.SightClassForAPI, of core.ProjectPathForAPI, query any) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: pattern, Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: sight, Description: "What Dispatch would store.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			core.WriteJSON(w, http.StatusOK, documentDryRunV2{Markdown: r.Pattern + "?" + r.URL.RawQuery})
		},
		Resource: "documents", Kind: core.KindComputationForAPI, DelegationRead: true, Query: query,
		Body:  core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: documentDryRunV2{}},
		Scope: core.ScopeNoWriteForAPI, ProjectOf: of, RefusalForm: core.RefusalProblem,
	}
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts", Versions: core.OnlyV2ForAPI, Description: "Upload a document, a file or a picture.",
		Resource: "documents", Kind: core.KindCollectionForAPI, Key: "{id}", Query: createDocumentV2Query{},
		Body: core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{}, Advice: displaymodel.WriteAdvice{}, OtherAdvice: []any{DocumentWriteAdvice{}},
			Also: []core.RouteAnswer{{Status: http.StatusOK, Body: documentDryRunV2{}}},
		},
		RefusalForm: core.RefusalProblem,
		By:          core.CaseBySentOr("none", "issue", "project", "agent"),
		Cases: core.Cases{
			"issue":   {Entry: issueUploadRow(s), Path: map[string]string{"key": "issue"}},
			"project": {Entry: projectUploadRow(s), Path: map[string]string{"key": "project"}},
			"agent":   {Entry: agentUploadRow(s), Path: map[string]string{"session_id": "agent"}},
			"none":    {Entry: ownerlessUploadRow()},
		},
		DryRun: core.Cases{
			"issue":   {Entry: documentDryRunEntry("/issues/{key}/document-dry-runs", core.SightPathForAPI, core.ProjectPathIssueForAPI, nil), Path: map[string]string{"key": "issue"}},
			"project": {Entry: documentDryRunEntry("/projects/{key}/document-dry-runs", core.SightPathForAPI, core.ProjectPathProjectForAPI, nil), Path: map[string]string{"key": "project"}},
			"agent":   {Entry: documentDryRunEntry("/agents/{session_id}/document-dry-runs", core.SightPathForAPI, core.ProjectPathSessionForAPI, nil), Path: map[string]string{"session_id": "agent"}},
			"none":    {Entry: documentDryRunEntry("/document-dry-runs", core.SightDeploymentForAPI, core.ProjectPathNoneForAPI, documentDryRunQuery{})},
		},
	}
})

func ownerlessUploadRow() core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/ownerless-documents", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightDeploymentForAPI, Description: "Refuses an upload that names no owner.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			core.WriteError(w, r, apicode.InvalidQuery, "a request names one of issue, project, agent")
		},
		Resource: "documents", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: ArtifactUploadV2{}},
		Scope: core.ScopeNoWriteForAPI, RefusalForm: core.RefusalProblem,
	}
}
