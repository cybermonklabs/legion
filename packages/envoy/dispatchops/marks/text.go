package marks

// Text says what the mark of each kind holds.
const Text = "A mark is the caller's own state on one object, a field that is null left " +
	"out: issue (id an issue key), pinned_items the issue's pinned items, each the kind and the id of " +
	"an ask, a comment, an event or a handoff, a message under the kind comment; agent (id a session) {cleared_before, read_through, unread_replies, pinned, pinned_at}, " +
	"unread_replies the session's replies to the caller's direct messages newer than both marks and not read by id; " +
	"artifact (id an artifact); thread (id an ask, or the root of a comment or an issue " +
	"message thread), a row only for a thread the caller wrote in or was mentioned in; " +
	"message (id the root of a direct conversation); ask snoozed_until"

// AnswerText says what the mark on an answer holds.
const AnswerText = "answer (id the answer_event_id that GET /api/v2/me/answers carries on the answer) " +
	"{agreed, agreed_at, answer_at, ask_id, current, through_token}, current whether the ask still holds the answer that the " +
	"caller agreed with, left out where agreed is false, and through_token the token or the session through which an agent " +
	"agreed, left out where the person did it in the browser. An answer that was recorded more than once is one mark: each of " +
	"its ids names it, and its row carries the first"

// AnswerWriteText says how the mark on an answer is written.
const AnswerWriteText = "answer, in items alone, agreed: true marks the caller's agreement with the answer and false takes " +
	"the mark off. An id that names no answer of an ask that the caller reads is 404 ANSWER_NOT_FOUND, and an answer that its ask " +
	"no longer holds is 409 ASK_ANSWER_CHANGED. An agent's agreement does not replace the one that the person made in the " +
	"browser, and an agent does not take that one off: the mark stays, updated does not count it, and kept, which is left out " +
	"while it is empty, names it as {kind, id}, the id as the item sent it. "

// HiddenAgentText says who writes the mark of an agent session that the credential does not read.
const HiddenAgentText = "While a project is private, only the person's own sign-in writes the mark of an agent " +
	"session that the credential does not read: any other credential gets 403 SESSION_SCOPE, whether or not the " +
	"session exists."

// WriteText says how the mark of each kind is written.
const WriteText = "issue: each field replaces the stored " +
	"one (last_read_seq from 0 to 2147483647, the largest event position the store holds), and a seq not above the " +
	"stored one is 409 PRECONDITION_FAILED with the stored mark as " +
	"state; every write appends user_state.updated. agent, " +
	"at least one: cleared_before replaces, read_through moves forward only, each RFC3339 and no more than a minute " +
	"ahead of the server, read_replies marks the session's own replies read by id, and pinned pins the session to the " +
	"caller's sidebar or unpins it. " + HiddenAgentText + " artifact read_version: replaces, from 0 to 2147483647 (the largest version " +
	"number the store holds). thread, at least one of " +
	"read_through and dismissed: read_through moves forward only, and dismissed true, which takes the version " +
	"GET /api/v2/me/threads answered for the thread, takes it out of the Inbox and marks it read only while that " +
	"version is still the thread's, so a dismissal buries no write nobody has read; dismissed false puts it back. " +
	"message: dismissed true, which takes the newest session reply and the " +
	"unread replies the page drew in the thread, takes it out of the Inbox only while those are still the thread's; " +
	"dismissed false puts it back. A dismissed true without the version, the newest reply or the unread replies that its " +
	"kind takes is 428 PRECONDITION_REQUIRED, and the text names the field that is missing. " +
	"ask snoozed_until: an RFC3339 time in the future replaces the snooze, and null " +
	"un-snoozes. A field that only the marks of other kinds take is 400 INVALID_INPUT, which names it and those kinds, and so is a " +
	"pinned item of an unknown kind or without an id. A field that no kind takes is ignored. A value its field refuses is 400 INVALID_STATE, but " +
	"an issue mark's actor naming a session other than the one the credential proved, or, where it proved none, one that now acts for another person or a Legion daemon's, 403 " +
	"ACTOR_SESSION_MISMATCH, and a snooze that is missing, malformed or not in the future 400 SNOOZE_INPUT."
