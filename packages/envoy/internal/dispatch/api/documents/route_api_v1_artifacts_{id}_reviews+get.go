package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/reviews",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "List a document's approval reviews. Each holds carries_version, the version of the person's approval that Dispatch carried to it (the version the person approved, however many carries stand between), null on every review that is no carry, whatever its reason says.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listArtifactReviews(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/artifacts/{id}/reviews"),
	ID:        &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []documentkit.ArtifactReviewRead{}},
})
