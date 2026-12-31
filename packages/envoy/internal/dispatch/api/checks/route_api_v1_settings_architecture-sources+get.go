package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/architecture-sources",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	Description: "List the architecture sources of every project that the caller sees, by project and then in the order each project added them.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listArchitectureSources(arg0, arg1)
	},
	Successor: core.DeletedFor(http.MethodGet, "/projects/{key}/architecture-sources").WhenNone("/projects"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []model.ArchitectureSource{}},
})
