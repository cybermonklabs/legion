//go:build testhooks

package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/agents/{session_id}/stream/_test/publish",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: publish one frame or seed an earlier page on every process's in-memory agent relay.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).publishAgentStreamFrame(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeSessionForAPI,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.TestHookOK{}, Params: publishFrameQuery{},
		OpaqueRequest: "the frame or history page, read whole without parsing; under " +
			"?as=responder it is read as {\"responding\": bool} instead",
		OptionalRequest: true,
	},
})
