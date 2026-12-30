package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1",
	Caller:      core.CallerRule{Kind: core.CallerNoneForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "This index: every route with its method, auth, and purpose. Its docs member names the guide to the routes, " + routeIndexDocs + ". A verified projected service-account token gets 401 UNAUTHORIZED.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getRouteIndex(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, ""),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: routeIndex{}},
})
