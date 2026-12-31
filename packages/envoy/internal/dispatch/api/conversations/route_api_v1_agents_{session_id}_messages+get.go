package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents/{session_id}/messages",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	Description: "A session's conversations, newest activity first. Issue messages are listed only when the caller may read the issue's project. While a project is private, a session whose conversation the caller may not read answers [].",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listAgentMessages(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/agents/{session_id}/messages"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []agentConversationRead{}},
})
