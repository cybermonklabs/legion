package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/asks/preflight", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Description: "Check an ask on a project document, and the image uploads planned before it, against the current document and project, as the uploads and POST /api/v2/artifacts/{id}/asks would check them. pictures names images already uploaded. Each upload names the file it will send, which is also its caption: Dispatch gives it the address its upload to the project would get once the earlier uploads are stored, refuses it as the upload would be refused, and checks the question with every picture's line. A 204 response means the checks passed. The route stores nothing.",
		Handler:     (&Server{Server: s}).preflightDocumentAsk,
		Resource:    "preflight", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CreateAskPreflightInput{}},
		Shape: core.RouteShape{Status: http.StatusNoContent, Refusals: core.AnchorRefusalAnswers()},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: documentkit.V2DocumentIDs(), NoRequestKey: true, GoingExempt: core.GoingWriteReadAsPost,
		Refusals: askPreflightRefusals(core.ProjectDocumentRefusals()...),
	}
})
