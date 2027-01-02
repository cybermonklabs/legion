package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/message-threads", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: core.ThreadLogText(
			"List an issue's message threads by their last activity. The list holds each thread whose first post was a message, was "+
				"sent to a recipient through a message route, is a person's comment on the issue whose request names one recipient in "+
				"mentions and gives a delivery, or is a notice of Dispatch to a task's session. A thread comes with every reply, whether or "+
				"not the reply was a message. Every other comment thread is on GET /api/v2/issues/{key}/comment-threads alone. Each item is "+
				"the thread as GET /api/v2/issues/{key}/messages answers it, and last_activity_at.",
			"person=in keeps each thread with an entry a person wrote, and each thread whose root has no target. person=none keeps each "+
				"thread whose root targets an agent, as role:<name> or session:<id>, and that holds no entry a person wrote. Neither value "+
				"keeps a thread whose root the Legion daemon of the issue's project wrote, the session legion-daemon:<PROJECT> "+
				"(legion-daemon:ACME on an ACME issue), whoever wrote its other entries, so each other thread is on the pages of exactly "+
				"one of the two.",
			threadLogLimitText),
		Handler:  (&Server{Server: s}).listIssueMessageThreadsV2,
		Resource: "message-threads", Kind: routing.KindLog, Position: core.ThreadPosition,
		Query:    messageThreadsV2Query{},
		List:     core.ThreadList,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[messageThreadLogItemV2]{}},
		Refusals: documentkit.ThreadLogRefusals(),
	}
})
