package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1",
	Caller:      routing.Caller{Kind: routing.CallerNone},
	Sight:       routing.SightDeployment,
	Description: "This index: every route with its method, auth, and purpose. Its docs member names the guide to the routes, " + routeIndexDocs + ".",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: s}).getRouteIndex(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, ""),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: routeIndex{}},
})
