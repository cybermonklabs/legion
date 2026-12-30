package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueInheritance, store.OwnerRecordsAgentMarkEvent},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/me/inbox/dismiss-by-type",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "Take out of the caller's Inbox, or with {restore: true} put back, every thread of the named thread types under the Inbox's own narrowing, as POST /api/v1/me/inbox/dismiss does with the narrowing, with type in place of kind: {type} (required) is one or more of question, decision, approval, comment, message and agent, as POST /api/v1/me/inbox/read-by-type reads it, so a list narrowed to comment and message takes no ask's thread. {dismiss_through} (required) and the narrowing's priority, urgency, project, and issue or artifact are read as POST /api/v1/me/inbox/dismiss reads them. It names no rows: a press that names its rows names them by id on POST /api/v1/me/inbox/dismiss, whatever their type. No type, an empty list and a value outside those six are 400 INVALID_QUERY, beside that route's own refusals. A build that does not serve this route answers it 404 rather than changing every thread. Answers {dismissed}, the number of threads it changed; a request that changes nothing answers 0 and appends no event.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).dismissInboxByType(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	WriteClass:  core.ScopeSessionForAPI,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: inboxDismissResponse{}, Request: inboxTypedDismissRequest{},
	},
})
