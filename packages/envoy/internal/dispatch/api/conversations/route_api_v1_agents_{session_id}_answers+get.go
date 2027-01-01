package conversations

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/{session_id}/answers",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightOpenOnlyForAPI,
	Description: "What people wrote that Dispatch delivered to one session, newest first by at, then by id: each ask's current answer (replaced when it changed an earlier answer), each comment at its current body (edited_at when edited; a resolved comment stays), each message at its current body (edited_at when edited), a deleted comment or message in its place with deleted_at and deleted_by and an empty text, and each ask a person declined to answer, once however it arrived. It reads the ask.answered, comment.created, message.created, message.answered and ask.resolved events a person wrote whose published_destinations hold the session's own topic, the session's message deliveries the listener took (targeted and broadcast messages, handed to the running session or queued for it) and its comment deliveries (mentions) in those same two states; of an ask's resolutions it lists the decline alone, and it never lists an agent's or the system's words, a retraction, a withdrawal, another resolution, a hand-back, or a delivery to a role: route's topic. Each item names its relation to the session. A session owns an ask when it wrote the ask or follows it, and only an owner is told that an ask is its own: for a comment, replied_on_your_ask (a reply in the thread of an ask the session owns) over mentioned_you over replied_in_a_comment_thread over commented_on_a_document over commented_on_an_issue; for a message, replied_to_your_message over sent_you_a_message; for an answer, answered_your_ask for an owner and answered_an_ask for any other session; for a decline, declined_your_ask for an owner and declined_an_ask for any other session. A session that does not own the ask reads a reply in its thread by the reason that delivered it: the issue's route, its claim, a credit on its primary document, or a mention. Each item carries the ask and its whole question on an answer, on a decline and on a reply in an ask's thread, whoever asked it, and its owner, dispatch:// ref and href (null owner and ref, and /agents/<session_id>/live, for a direct message). A decline carries a kind of its own, declined, at the resolution's own time, its id the ask's, and its words in two parts: text, the person's own note, empty when they wrote none, and, on declined_your_ask alone, dispatch_words, the sentences Dispatch wrote for the asking agent; nobody chose an option, so it carries no selected. ?since= (RFC3339, default 72 hours ago; older than 7 days or in the future is 400 INVALID_QUERY) starts the window; ?max_chars= (1-100000, else 400 INVALID_QUERY) stops the list after the item whose words take the running sum past it, counting the UTF-16 units of text and, on a decline that carries them, of dispatch_words beside it, while total counts every item in the window; {session_id, since, total, items}. A session_id that is not a session id is 400 INVALID_SESSION_ID, as on the agent artifact routes. " +
		sessionAnswersReadAccess + " " +
		"?command_outcomes=true also includes failed accepted commands with a recorded outcome or a recognized stopped receipt. " +
		"Without it, an accepted command whose attempt failed is left out unless its message reached the session another way. A value other than one true or false is 400 INVALID_QUERY." +
		" On a database of production size and shape, the partial GIN index events_person_words_destinations " +
		"reads by session topic and window start in one index condition. Migration 20261125131000 defines the " +
		"index. For a window with few events from people, the planner can read " +
		"events_person_words_with_declines by time and then filter by topic." +
		" A read of the present that names no max_chars carries cursor, opaque, at the event log's horizon; a read with max_chars, or at a cut, carries none. " +
		"?after=<cursor> answers what changed since the read that answered it, {session_id, cursor, changed, removed}: changed is each item a write since touched that this list renders over the last 7 days, at its current words, newest first; " +
		"removed names by kind and id each such item the caller may read that the session reached but the list no longer renders; cursor is the next read's. " +
		"An item that changed through no event naming it, such as its issue's title or its document's name, keeps what the session last read until it reads the whole list again, and so does one whose event, written more than 72 hours before the cursor, the outbox published only after the read that answered the cursor. " +
		"An item whose copy the outbox recorded as sent to the session only after it had published the item's event can be missing until the session reads the whole list again. " +
		"after beside since or max_chars, a second after, or an after no read answered is 400 INVALID_QUERY; a cursor the event log no longer holds (its event gone, or its id naming another event once the log was reset, or the log after it older than 7 days), or one more than 250 events behind the log's horizon, is 409 ANSWERS_CURSOR_STALE, and the caller reads the whole list again.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).ListSessionAnswers(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/agents/{session_id}/answers"),
	Read:      core.Read{Writes: core.ReadWritesNothing, AsOf: core.AsOfAnswers, AtACut: "At a cut the window counts from the cut: since defaults to 72 hours before the cut, a since more than 7 days before the cut is 400 INVALID_QUERY, and a since after the cut answers no items. Each item has its words at the cut. An event in the window counts as outbox delivery to the session only if published_at is at or before the cut. If an event for an item the caller may read names the session's topic but has no such publication time, the answer leaves out both items and total. The answer carries no cursor, and an after read answers no change and the cursor it was given."},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.SessionAnswersResponse{}, Params: apiaccess.SessionAnswersQuery{},
		Also: []core.RouteAnswer{{Status: http.StatusOK, Body: displaymodel.SessionAnswersChanges{}}},
	},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/items", Reason: asof.ReasonSessionPublication},
		{Pointer: "/items/*/ask/question", Reason: asof.ReasonAskWording},
		{Pointer: "/items/*/ask/question_tree", Reason: asof.ReasonAskWording},
		{Pointer: "/total", Reason: asof.ReasonSessionPublication},
	},
})
