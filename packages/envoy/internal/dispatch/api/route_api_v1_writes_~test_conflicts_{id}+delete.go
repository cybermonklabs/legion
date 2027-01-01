//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/writes/_test/conflicts/{id}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Test hook: disarm the conflict that POST /api/v1/writes/_test/conflicts answered id for. Answers 204, also for an id that is armed no longer.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: s}).disarmWriteConflict(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	ID:         &routing.IDRoute{Reason: "a test hook's id of an armed conflict in this process, not of a stored object"},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
