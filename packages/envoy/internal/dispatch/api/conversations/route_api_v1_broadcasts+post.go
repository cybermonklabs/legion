package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/broadcasts",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOpenOnly,
	Description: "Send one message to many sessions: {body, delivery, session_ids}, one targeted message per recipient under a shared broadcast, answered once it is committed while each recipient's delivery runs behind the answer. A selected session the Envoy listener knows and that is not running is a recipient like any other, its copy stored for it and its attempt recorded queued; one the listener knows nothing about or the caller may not see, or that does not advertise the mode, is excluded and named in the response, never switched to another mode. Under an Idempotency-Key header (as every POST and PATCH takes one), a repeat with the same request answers 201 at once with the broadcast the key made, the attempts of every recipient the caller may read as they stand and the first answer's exclusions, Idempotency-Replayed: ?1, and puts every recipient it still owes on its way behind the answer. A recipient a stopped process left owed is resumed by the server's delivery sweep whether anyone asks again or not.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).CreateBroadcast(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Replay: func(s *core.Server) core.KeyedReplay {
		return broadcastReplay((&Server{Server: s}).Server)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/broadcasts"),
	WriteClass: routing.ScopeDeployment,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: broadcastCreated{}, Request: CreateBroadcastInput{},
	},
})
