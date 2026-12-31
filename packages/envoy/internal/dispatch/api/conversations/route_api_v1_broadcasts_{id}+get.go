package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/broadcasts/{id}",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	Description: "One broadcast with the delivery attempts and replies of every recipient whose copy the caller may read, recipients in the order the send named them; a broadcast from before that order was stored falls back to created_at, id.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getBroadcast(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/broadcasts/{id}"),
	ID:        &core.IdRoute{Reason: "a broadcast id: one send to many sessions"},
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: BroadcastRead{}},
})
