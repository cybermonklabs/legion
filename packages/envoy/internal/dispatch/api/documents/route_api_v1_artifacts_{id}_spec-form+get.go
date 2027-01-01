package documents

import (
	"net/http"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/spec-form",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Read the form of The Spec in one version of a document, with no side effect: ?version=N, or the latest settled version. " + specFormText +
		"The version parameter must be an integer from 1 to " + strconv.FormatInt(maxApprovalVersion, 10) +
		". An invalid version " +
		"parameter returns 400 INVALID_QUERY. Without a version parameter, a document with no settled version " +
		"returns 409 NO_VERSION.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getArtifactSpecForm(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/artifacts/{id}/spec-form"),
	ID:        &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: specFormRead{}, Params: specFormQuery{},
	},
})
