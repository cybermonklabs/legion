package conversations

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/{session_id}/answers",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "What people wrote that Dispatch addressed to one session, newest first by at, then by id: each ask's current answer (replaced when it changed an earlier answer), each comment at its current body (edited_at when edited; a resolved comment stays), each message at its current body (edited_at when edited), a deleted comment or message in its place with deleted_at and deleted_by and an empty text, and each ask a person declined to answer, once however it arrived. " +
		"It reads the ask.answered, comment.created, message.created, message.answered and ask.resolved events a person wrote of which Dispatch recorded the session as a recipient (the issue's route, its claim, a credit on its primary document, the author or a follower of what the event answers, or a party an answer names, which each write records at its commit on a server with DISPATCH_RECIPIENTS_AT_COMMIT=on, and which for any other event the outbox records once its copy reached the session's subject, or the recipients' catch-up pass from the copies an older outbox recorded), from that record, so that a recipient recorded at the commit is read whether or not a copy reached the session; " +
		"the session's message deliveries the listener took (targeted and broadcast messages, handed to the running session or queued for it) and its comment deliveries (mentions) in those same two states; " +
		"and the messages and mentions whose own write (the post's create, or an edit that adds a mention) committed a delivery to the session, from that commit until the delivery's receipt, and where that receipt says that a Retry of the message in another mode replaced the attempt, until a later attempt's receipt (a / or ! command that a person sent to the session itself, outside a broadcast copy's thread, whose newest attempt is a steer or an aside, has the command_outcome not_known meanwhile); a delivery that any other Retry or an older build opened is listed once the listener takes it. " +
		"A delivery that ended failed or refused is listed by no source. Of an ask's resolutions it lists the decline alone, and it never lists an agent's or the system's words, a retraction, a withdrawal, another resolution, a hand-back, or what reached a role: a role names no session. " +
		"Each item names its relation to the session. A session owns an ask when it wrote the ask or follows it, and only an owner is told that an ask is its own: for a comment, replied_on_your_ask (a reply in the thread of an ask the session owns) over mentioned_you over replied_in_a_comment_thread over commented_on_a_document over commented_on_an_issue; for a message, replied_to_your_message over sent_you_a_message; for an answer, answered_your_ask for an owner and answered_an_ask for any other session; for a decline, declined_your_ask for an owner and declined_an_ask for any other session. A session that does not own the ask reads a reply in its thread by the reason that addressed it: the issue's route, its claim, a credit on its primary document, or a mention. Each item carries the ask and its whole question on an answer, on a decline and on a reply in an ask's thread, whoever asked it, and its owner, dispatch:// ref and href (null owner and ref, and /agents/<session_id>/live, for a direct message). A decline carries a kind of its own, declined, at the resolution's own time, its id the ask's, and its words in two parts: text, the person's own note, empty when they wrote none, and, on declined_your_ask alone, dispatch_words, the sentences Dispatch wrote for the asking agent; nobody chose an option, so it carries no selected. ?since= (RFC3339, default 72 hours ago; older than 7 days or in the future is 400 INVALID_QUERY) starts the window; ?max_chars= (1-100000, else 400 INVALID_QUERY) stops the list after the item whose words take the running sum past it, counting the UTF-16 units of text and, on a decline that carries them, of dispatch_words beside it, while total counts every item in the window; {session_id, since, total, items}. A session_id that is not a session id is 400 INVALID_SESSION_ID, as on the agent artifact routes. " +
		sessionAnswersReadAccess + " " +
		"?command_outcomes=true also includes failed accepted commands with a recorded outcome or a recognized stopped receipt. " +
		"Without it, an accepted command whose attempt failed is left out unless its message reached the session another way. A value other than one true or false is 400 INVALID_QUERY." +
		" It reads the session's recipients in the window through the partial index event_recipients_session, by the session and the event's time (migration 20261223090100), " +
		"and its pending deliveries through delivery_intents_session_target, by the session's target and the delivery's time (migration 20261223090102)." +
		" A read of the present that names no max_chars carries cursor, opaque and versioned by its membership rules, at the event log's horizon, where it proves within a second that every event committed before the request is at or below that horizon; " +
		"while an older transaction that wrote an event stays open past that second, it lists every item as the present holds it, a write committed behind that transaction among them, and carries no cursor. A client that gets no cursor waits before it reads again: a later read carries one once that transaction has ended. A read with max_chars, or at a cut, carries none. " +
		"?after=<cursor> answers what changed since the read that answered it, {session_id, cursor, changed, removed}. After reads cover the session's list of the 7 days before each read, whatever since the first full read used: changed is each item a write since touched that this list renders at its current words, newest first, an item older than that since among them; " +
		"removed names by kind and id each such item the caller may read that the list held at the cursor, however old, and no longer renders: one that aged past the 7 days, and one the full read's since left out, which the client does not hold and deletes as no change; cursor is the next read's. " +
		"An item that changed through no event naming it, such as its issue's title, its document's name or its age past the 7 days, keeps what the session last read until it reads the whole list again or a write touches it, and so does one whose event, written more than 72 hours before the cursor, gained its recipient row only after the read that answered the cursor (an event whose write recorded no recipient, or one an older build's outbox published). " +
		"An item whose copy the outbox recorded as sent to the session only after it had published the item's event can be missing until the session reads the whole list again. " +
		"An older build's process that changes a delivery attempt or a delivery intent with no receipt or event is not seen by an after read until the session reads its whole list again: an older build's reply to a mention writes no receipt, so where a successor session wrote its comment.answered, the original session's after read misses the mention. " +
		"While the recipients' catch-up pass waits on a long transaction, every session's next cursor holds at the oldest published event the pass has not passed that the caller may read, and an after read re-reads the session's rows from there, never from more than 72 hours before the cursor's event, so it can name again as changed an item it already answered; so it does, at every read, for an event whose write recorded no recipient, once the outbox recorded the session's copy and still owes another, until that event is published. " +
		"after beside since or max_chars, a second after, or a malformed cursor is 400 INVALID_QUERY. A well-formed cursor from the older membership rules is 409 ANSWERS_CURSOR_STALE. " +
		"A cursor the event log no longer holds (its event gone, or its id naming another event once the log was reset, or the log after it older than 7 days), or one more than 250 events behind the log's horizon, is also 409 ANSWERS_CURSOR_STALE. So is a cursor after which the caller gained a project (one made public, or one that took the caller as its owner, or named the caller or a group that holds the caller), because no later event names what that project held already. A project that was public at the cursor is no such gain, unless the caller is a restricted member. No event records that a restricted member became a full one, so after that change read the whole list again. " +
		"After an incompatible-cursor refusal, read the whole list with no after and replace the cached items and cursor rather than merging them. An older server refuses this build's cursor with 400 INVALID_QUERY; requests that alternate between builds during a rollout can require repeated full-list replacements. " +
		"The agent host's readSessionAnswers requests max_chars and a full list, not an incremental cursor.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).ListSessionAnswers(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/agents/{session_id}/answers"),
	Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the window counts from the cut: since defaults to 72 hours before the cut, a since more than 7 days before the cut is 400 INVALID_QUERY, and a since after the cut answers no items. Each item has its words at the cut. " +
		"A recipient that a write recorded at its commit counts where its event was written by the cut; any other recipient counts only where its event's published_at is at or before the cut, whenever it was recorded. " +
		"A delivery that a post's own write committed counts where it was committed by the cut and had by the cut no receipt, or none but those of attempts that a Retry of the message in another mode replaced, whatever it ended in; a delivery the listener took counts where its receipt is at or before the cut, and a delivery that any other Retry or an older build opened counts only so; with command_outcomes=true, an accepted command whose attempt had failed by the cut with a recorded outcome or a recognized stopped receipt counts too. " +
		"The answer carries no cursor, and an after read answers no change and the cursor it was given."},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.SessionAnswersResponse{}, Params: apiaccess.SessionAnswersQuery{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: displaymodel.SessionAnswersChanges{}}},
	},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/items/*/ask/question", Reason: asof.ReasonAskWording},
		{Pointer: "/items/*/ask/question_tree", Reason: asof.ReasonAskWording},
	},
})
