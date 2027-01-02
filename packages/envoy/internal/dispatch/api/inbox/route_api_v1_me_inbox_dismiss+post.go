package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/me/inbox/dismiss",
	Caller:  routing.Caller{Kind: routing.CallerPerson},
	Sight:   routing.SightOpenOnly,
	Description: "Take threads out of the caller's Inbox, or put them back: {threads} (the row ids reply:<thread id> and agent:<root message id>) with {seen_replies}, or the Inbox's own narrowing - kind, priority, urgency, project, and issue or artifact, as POST /api/v1/me/inbox/read reads them - with {dismiss_through} (RFC3339, required with the narrowing; stored as no later than now; missing, unparsable or more than a minute ahead of the server is 400 INVALID_STATE), never both (400 INVALID_QUERY). seen_replies is what the page drew in each row threads names, keyed by that same row id, and a dismissal naming threads without it is 400 INVALID_QUERY: a reply: row's entry is {version}, that row's version as GET /api/v1/me/replies answered it, and an agent: row's is {newest_reply, unread_replies}, that row's reply.id and the ids it drew as unread. The mark is written only while the row still holds what the page drew, so a dismissal buries no write nobody has read. A restore takes no seen_replies, and neither does the narrowing, where the server draws the rows itself (each 400 INVALID_QUERY). With the narrowing it changes exactly the threads GET /api/v1/me/replies answers under it whose newest reply, or whose dismissal, is at or before dismiss_through. {restore: true} clears the marks instead of writing them, so the threads are in the Inbox again. Dismissing marks a thread read as well, so a dismissed thread never counts as unread, and a later write by somebody else clears the mark and brings the thread back unread. The caller's own reply leaves the thread in the state it had before. An Ask row's id, a row id of neither shape and an id that is not a uuid are 400 INVALID_QUERY. Answers {dismissed}, the number of threads it changed; a request that changes nothing answers 0 and appends no event. It takes the lock order and appends the events POST /api/v1/me/inbox/read does: one user_thread_state.updated per project and one user_agent_state.updated per session it touched." +
		" Reading a thread or using Mark all read does not remove it from the Inbox. Dismiss the thread to " +
		"remove it from the Inbox. An agent: row has no version. Its newest_reply is " +
		"reply.id. Its unread_replies is unread_reply_ids, which can be empty. A write by another person or " +
		"session advances the Reply row's version. The request time cannot replace the version check. " +
		"Seven seen_replies errors return 400 INVALID_QUERY. (1) A " +
		"threads row has no entry. (2) An entry key names no row in threads. (3) A reply: entry has no valid " +
		"version. version must be a non-negative integer. (4) An agent: entry has no valid newest_reply " +
		"string or unread_replies array of strings. The server ignores unknown fields in both entry types and " +
		"in the request body. A field of the wrong type or a missing required field fails validation. (5) A " +
		"newest_reply or unread_replies ID is not a UUID. (6) A restore includes seen_replies. A restore " +
		"clears the marks without checking the displayed replies. (7) A filtered request includes " +
		"seen_replies. The server reads the rows itself for that form. A dismissal also marks the thread " +
		"read, so a dismissed thread counts as unread nowhere. The dismissal of an agent: row covers the replies " +
		"that the caller may read. A person's own answer, decline or approval " +
		"review that answers an approval request dismisses the ask's thread at the write's time in the " +
		"same transaction. A person's own reply leaves the thread in the Inbox if it was there, and leaves " +
		"it dismissed if it was dismissed. A reply to an agent from the person's own sign-in marks the replies above it read. A later " +
		"write by somebody else brings a dismissed thread back unread, except a thread the caller muted (member " +
		"muted of a thread mark, PATCH /api/v2/me/marks), and an Agent reply does so for each caller who may read " +
		"it; restore also ends a mute.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).dismissInbox(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks"),
	WriteClass:  routing.ScopeSession,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: inboxDismissResponse{}, Request: inboxDismissRequest{},
	},
})
