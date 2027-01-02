//go:build testhooks

package platform

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/writes/_test/slow",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: {method, path, delay_ms, refuse_notice} delays every keyed run of that method and path by delay_ms after its key is claimed, on the handler's own context. " +
		"refuse_notice is accepted only for POST /api/internal/issues/<key>/notices or POST /api/v2/issues/<key>/notice-comments, and makes its keyed run answer a stored 403 ACTOR_SESSION_MISMATCH. " +
		"delay_ms: 0 with refuse_notice absent or false disarms both behaviors.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).armSlowWrite(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: core.TestHookOK{}, Request: slowWriteInput{}},
})
