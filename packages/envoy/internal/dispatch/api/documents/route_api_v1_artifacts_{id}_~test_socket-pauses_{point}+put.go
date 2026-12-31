//go:build testhooks

package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/socket-pauses/{point}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Test hook: park the token step of the document's next socket on this process at a point (before-token, after-token-read).",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).armSocketPause(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
