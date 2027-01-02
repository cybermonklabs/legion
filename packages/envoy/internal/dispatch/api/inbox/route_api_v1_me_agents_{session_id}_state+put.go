package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/agents/{session_id}/state",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOpenOnly,
	Description: "Clear an agent's conversation for the caller (cleared_before hides exchanges at or before it), mark it read (read_through only moves forward), mark some of its replies read (read_replies, the session's own messages, each where the caller has read the session's replies before it in the conversation), and/or pin it to the caller's sidebar (pinned: true pins it, false unpins it, and neither touches the Clear); answers the session's state, as GET /api/v1/me/agents/state gives it. " + hiddenAgentMarkText,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putUserAgentState(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=agent", "id={session_id}"),
	WriteClass:  routing.ScopeSession,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: UserAgentState{}, Request: userAgentStateInput{},
	},
})
