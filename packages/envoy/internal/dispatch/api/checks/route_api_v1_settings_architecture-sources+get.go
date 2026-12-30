package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/architecture-sources",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightUntilPrivate,
	Description: "List every project's architecture sources, by project and then in the order each project added them.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listArchitectureSources(arg0, arg1)
	},
	Successor: core.DeletedFor(http.MethodGet, "/projects/{key}/architecture-sources").WhenNone("/projects"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []model.ArchitectureSource{}},
})
