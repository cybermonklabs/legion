package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/reviews",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "List a document's approval reviews. Each holds carries_version, the version of the person's approval that Dispatch carried to it (the version the person approved, however many carries stand between), null on every review that is no carry, whatever its reason says.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listArtifactReviews(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/artifacts/{id}/reviews"),
	ID:        &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []documentkit.ArtifactReviewRead{}},
})
