//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/write-pauses/{point}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: park the document's next write of caller content on this process at a point (after-read: its request read, before its transaction takes a lock).",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).armWritePause(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Reason: "a test hook's document id, naming the document a write will reach rather than one the hook reads"},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
