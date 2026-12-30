package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/asks/preflight", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Description: "Check an ask and its planned image uploads against the current issue. A 204 response means the checks passed. The route stores nothing.",
		Handler:     (&server{Server: s}).preflightIssueAsk,
		Resource:    "preflight", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CreateAskPreflightInput{}},
		Shape: core.RouteShape{Status: http.StatusNoContent, Refusals: core.AnchorRefusalAnswers()},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		NoRequestKey: true, GoingExempt: core.GoingWriteReadAsPost,
		Refusals: askPreflightRefusals(core.IssueMissingRefusal, core.IssueClosedRefusal, core.AnchorDocumentMissingRefusal),
	}
})
