//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/database/_test/forget",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: every process forgets the answers it kept from the database, keyed by its ids and counts, and keeps its pools.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).forgetDatabase(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: core.TestHookOK{}},
})
