//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/_test/recovery-holds",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightDeploymentForAPI,
	Description: "Test hook: {artifact_id, delay_ms} has the document's room, the next time it fails on this process, come back only after delay_ms. " +
		"delay_ms: 0 disarms it and ends a hold that runs. Answers 204.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).holdRoomRecovery(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: roomRecoveryHoldInput{}},
})
