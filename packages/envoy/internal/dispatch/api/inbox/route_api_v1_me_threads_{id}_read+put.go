package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/threads/{id}/read",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	Description: "Move the caller's read mark on one thread forward to {read_through} (RFC3339; stored as no later than now; more than a minute ahead of the server is 400 INVALID_STATE). It only moves forward; a thread the caller never wrote in writes nothing; 204 either way. A non-uuid id is 400 THREAD_ID_INPUT.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).putThreadRead(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=thread"),
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Reason: "a thread id: the root of a conversation, and no read of the message it names"},
	Shape:       core.RouteShape{Status: http.StatusNoContent, Request: threadReadInput{}},
})
