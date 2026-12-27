package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/me/inbox/read-by-type",
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "Mark every unread Inbox thread of the named thread types read in one write, as POST /api/v1/me/inbox/read does, with type in place of kind: {type} (required) is one or more of the types the Inbox's Type filter draws a thread row as - question, decision and approval for the thread of an ask of that type (the row's ask_type, as GET /api/v1/me/replies answers it), comment for a comment thread, message for an issue message thread and agent for an Agent row - so a list narrowed to comment and message marks no ask's thread. {read_through} (required) and the narrowing's priority, urgency, project, and issue or artifact are read as POST /api/v1/me/inbox/read reads them. No type, an empty list and a value outside those six are 400 INVALID_QUERY, beside that route's own refusals. A build that does not serve this route answers it 404 rather than marking every thread. Answers {marked}, the number of threads marked; a request that moves nothing answers 0 and appends no event.",
	Handler:     (*server).markInboxReadByType,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass:  scopeSession,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape: routeShape{
		Status: http.StatusOK, Response: inboxReadResponse{}, Request: inboxTypedReadRequest{},
	},
})
