package documents

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "List a project's documents." +
		"\n\n" +
		"List the project's non-primary artifacts. Use ?unlinked=true to restrict the list to artifacts with " +
		"no issue. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and " +
		"deleted_by, beside unlinked=true or without it, and a value other than true or false is 400 INVALID_QUERY.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listProjectArtifacts(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/projects/{key}/artifacts"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route lists the documents that the project held then, each with its name, its versions and its approval at the cut. " + AsOfRemovedDocumentNotListed},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []documentkit.ArtifactRead{}, Params: apiaccess.ProjectArtifactsQuery{},
	},
	AbsentFields: asof.DocumentFields("/*"),
})
