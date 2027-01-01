package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/asks/preflight", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Description: "Check an ask, and the image uploads planned before it, against the current issue, as the uploads and POST /api/v2/issues/{key}/asks would check them. pictures names images already uploaded. Each upload names the file it will send, which is also its caption: Dispatch gives it the address its upload would get once the earlier uploads are stored, refuses it as the upload would be refused, and checks the question with every picture's line. under, after and responds_to are checked against the issue's conversation tree as the ask would read them. A 204 response means the checks passed. The route stores nothing.",
		Handler:     (&Server{Server: s}).preflightIssueAsk,
		Resource:    "preflight", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CreateAskPreflightInput{}},
		Shape: core.RouteShape{Status: http.StatusNoContent, Refusals: core.AnchorRefusalAnswers()},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		NoRequestKey: true, GoingExempt: core.GoingWriteReadAsPost,
		Refusals: askPreflightRefusals(documentkit.IssueMissingRefusal, core.IssueClosedRefusal, core.AnchorDocumentMissingRefusal, conversationkit.UnderRefusal, conversationkit.AfterRefusal, conversationkit.RespondsToRefusal),
	}
})
