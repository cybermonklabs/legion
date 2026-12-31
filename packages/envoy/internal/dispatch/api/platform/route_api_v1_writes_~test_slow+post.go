//go:build testhooks

package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/writes/_test/slow",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightDeploymentForAPI,
	Description: "Test hook: {method, path, delay_ms, refuse_notice} delays every keyed run of that method and path by delay_ms after its key is claimed, on the handler's own context. " +
		"refuse_notice is accepted only for POST /api/v2/issues/<key>/notice-comments and makes its keyed run answer a stored 403 ACTOR_SESSION_MISMATCH. " +
		"delay_ms: 0 with refuse_notice absent or false disarms both behaviors.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).armSlowWrite(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: core.TestHookOK{}, Request: slowWriteInput{}},
})
