package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents/{session_id}/messages",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightUntilPrivate,
	Description: "A session's conversations, newest activity first. Issue messages are listed only when the caller may read the issue's project.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listAgentMessages(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/agents/{session_id}/messages"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []agentConversationRead{}},
})
