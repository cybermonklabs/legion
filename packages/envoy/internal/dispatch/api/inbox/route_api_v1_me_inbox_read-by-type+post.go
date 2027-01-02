package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/me/inbox/read-by-type",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOpenOnly,
	Description: "Mark every unread Inbox thread of the named thread types read in one write, as POST /api/v1/me/inbox/read does, with type in place of kind: {type} (required) is one or more of the types the Inbox's Type filter draws a thread row as - question, decision and approval for the thread of an ask of that type (the row's ask_type, as GET /api/v1/me/replies answers it), comment for a comment thread with no check-in, check-in for a comment thread with a check-in that is not removed, message for an issue message thread and agent for an Agent row - so a list narrowed to comment and message marks no ask's thread and no thread with a check-in. {read_through} (required) and the narrowing's priority, urgency, project, and issue or artifact are read as POST /api/v1/me/inbox/read reads them. No type, an empty list and a value outside those seven are 400 INVALID_QUERY, beside that route's own refusals. A build that does not serve this route answers it 404 rather than marking every thread. Answers {marked}, the number of threads marked; a request that moves nothing answers 0 and appends no event.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).markInboxReadByType(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	WriteClass:  routing.ScopeSession,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks"),
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: inboxReadResponse{}, Request: inboxTypedReadRequest{},
	},
})
