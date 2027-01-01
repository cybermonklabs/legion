package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/artifacts",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "List an issue's documents and files. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and deleted_by, and a value other than true or false is 400 INVALID_QUERY. versions=latest returns only the latest and most recently reviewed versions, with version_count for the full history.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listArtifacts(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/issues/{key}/artifacts"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route lists the documents and files that the issue held then, each with its name, its versions and its approval at the cut. " + AsOfRemovedDocumentNotListed},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []documentkit.ArtifactRead{}, Params: issueArtifactsQuery{}},
	AbsentFields: asof.DocumentFields("/*"),
})
