//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/room-faults",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: {drop_sent, drop_received, hold, drop_legacy, reread_off, reread_ticks_off, outage_renewal_off, owner_closed} " +
		"sets every fault of this process's document rooms at once, so a fault the body leaves out ends, those that DISPATCH_TEST_ROOM_REREAD, DISPATCH_TEST_ROOM_OUTAGE_RENEWAL and DISPATCH_TEST_ROOM_DROP_LEGACY set among them. " +
		"drop_sent and drop_received name kinds of room bus message: relay, signal, awareness, query, owner. " +
		"hold keeps relay, signal or awareness messages in the sending queue until a later PUT leaves the kind out. " +
		"drop_legacy names PostgreSQL channels of the document rooms whose notifications this process ignores: dispatch_doc_awareness is the only one. " +
		"reread_off stops every reread of the stored rooms, and reread_ticks_off only the one that comes with each interval. outage_renewal_off keeps a process with no bus connection from repeating its outage marks. owner_closed leaves the process's own subject, so another process reads it as gone. " +
		"Answers 204; an unknown kind or channel is 400 INVALID_BODY and changes nothing.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).setRoomFaults(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: roombus.FaultSettings{}},
})
