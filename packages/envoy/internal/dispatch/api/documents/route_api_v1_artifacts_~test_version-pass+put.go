//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/_test/version-pass",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: run the version pass in this process until no document is owed and its sweep has finished, and answer its totals.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).runVersionPassHook(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: versionPassHookAnswer{}},
})
