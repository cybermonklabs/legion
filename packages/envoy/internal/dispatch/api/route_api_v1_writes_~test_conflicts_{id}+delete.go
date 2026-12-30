//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/writes/_test/conflicts/{id}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: disarm the conflict that POST /api/v1/writes/_test/conflicts answered id for. Answers 204, also for an id that is armed no longer.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).disarmWriteConflict(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	ID:         &core.IdRoute{Reason: "a test hook's id of an armed conflict in this process, not of a stored object"},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
