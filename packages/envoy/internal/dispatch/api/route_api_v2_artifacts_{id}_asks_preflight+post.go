package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/asks/preflight", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Description: "Check an ask on a project document and its planned image uploads against the current document and project. A 204 response means the checks passed. The route stores nothing.",
		Handler:     (&server{Server: s}).preflightDocumentAsk,
		Resource:    "preflight", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CreateAskPreflightInput{}},
		Shape: core.RouteShape{Status: http.StatusNoContent, Refusals: core.AnchorRefusalAnswers()},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: v2DocumentIDs(), NoRequestKey: true, GoingExempt: core.GoingWriteReadAsPost,
		Refusals: askPreflightRefusals(projectDocumentRefusals()...),
	}
})
