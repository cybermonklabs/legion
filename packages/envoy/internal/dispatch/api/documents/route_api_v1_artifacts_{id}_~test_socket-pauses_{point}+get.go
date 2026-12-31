//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/socket-pauses/{point}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: wait until a document socket's token step parks at the armed pause.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).awaitSocketParked(arg0, arg1)
	},
	TestHook: true,
	ID:       &core.IdRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:     core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: socketPauseState{}, Params: socketPauseQuery{},
	},
})
