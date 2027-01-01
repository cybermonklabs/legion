package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/broadcasts/{id}",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOpenOnly,
	Description: "One broadcast with the delivery attempts and replies of every recipient whose copy the caller may read, recipients in the order the send named them; a broadcast from before that order was stored falls back to created_at, id.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getBroadcast(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/broadcasts/{id}"),
	ID:        &routing.IDRoute{Reason: "a broadcast id: one send to many sessions"},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: BroadcastRead{}},
})
