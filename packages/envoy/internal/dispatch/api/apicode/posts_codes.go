package apicode

import (
	"net/http"
)

var (
	AcceptAlreadyAccepted      = both("ACCEPT_ALREADY_ACCEPTED", http.StatusConflict, "An attempt of this message was already accepted.")
	AcceptFailed               = both("ACCEPT_FAILED", http.StatusConflict, "The attempt failed, and only a pending, sent or queued attempt is taken as the session's turn.")
	AcceptForbidden            = both("ACCEPT_FORBIDDEN", http.StatusForbidden, "A session accepts only its own delivery, under a bearer credential.")
	AcceptNotAsideOrSteer      = both("ACCEPT_NOT_ASIDE_OR_STEER", http.StatusConflict, "The attempt was sent neither as a Send nor as an Aside, and only those are taken as the session's turn.")
	AcceptNotDirect            = both("ACCEPT_NOT_DIRECT", http.StatusConflict, "Only a direct message to this session, on no issue and from no broadcast, is taken as its turn.")
	AcceptNotRequestedByAuthor = both("ACCEPT_NOT_REQUESTED_BY_AUTHOR", http.StatusConflict, "The attempt was requested by someone other than the person who wrote the message.")
	AcceptNotRequestedByPerson = both("ACCEPT_NOT_REQUESTED_BY_PERSON", http.StatusConflict, "No person requested the attempt.")
	AcceptNotWrittenByPerson   = both("ACCEPT_NOT_WRITTEN_BY_PERSON", http.StatusConflict, "Only a message a person wrote is taken as the session's turn.")
	AcceptStale                = both("ACCEPT_STALE", http.StatusConflict, "The attempt was requested more than a minute ago.")
	AcceptSuperseded           = both("ACCEPT_SUPERSEDED", http.StatusConflict, "The attempt is not the message's latest attempt.")
	AcceptWrittenByAgent       = both("ACCEPT_WRITTEN_BY_AGENT", http.StatusConflict, "An agent acting for the person wrote the message, so it is shown as a card rather than taken as the session's turn.")
)

var (
	AlreadyActioned = both("ALREADY_ACTIONED", http.StatusConflict, "The action was taken already: the suggestion was decided, or a later assignment supersedes the session move, or the Sandbox already has a reservation or assignment.")
)

var (
	BroadcastEmpty    = v2Only("BROADCAST_EMPTY", http.StatusBadRequest, "No selected session can receive the broadcast; the error says why each was left out.")
	BroadcastInput    = v2Only("BROADCAST_INPUT", http.StatusBadRequest, "The broadcast's input is invalid: its delivery is not btw, aside or steer, it names no session, too many sessions, or a session id Dispatch does not send to.")
	BroadcastNotFound = v2Only("BROADCAST_NOT_FOUND", http.StatusNotFound, "No broadcast has the id the request names.")
)

var (
	CommentIDInput  = both("COMMENT_ID_INPUT", http.StatusBadRequest, "The comment id in the path is not a whole UUID.")
	CommentNotFound = both("COMMENT_NOT_FOUND", http.StatusNotFound, "The comment or its delivery was not found: for example no comment the caller can see has the id the request names, the comment has no mentions to deliver, or it has no delivery of the named target and attempt.")
)

var (
	DecisionBlockInBody = both("DECISION_BLOCK_IN_BODY", http.StatusBadRequest, "The body of a post or of a run report holds an ask block, which nobody can answer where it stands: ask the question as an ask block in the issue's own document, or open an ask.")
)

var (
	DeleteContended = both("DELETE_CONTENDED", http.StatusConflict, "A send of the post moved while the delete was being written, so nothing was written; the same delete can be sent again.")
)

var (
	InvalidComment = both("INVALID_COMMENT", http.StatusBadRequest, "The comment's input is invalid: for example its body is empty, its blocks name no base_revision, or a reply's reply_to, quote or occurrence names nothing it can answer.")
)

var (
	InvalidMessage = both("INVALID_MESSAGE", http.StatusBadRequest, "The message's input is invalid: for example its body is empty, or a reply's in_reply_to_block, quote or occurrence names nothing it can answer.")
)

var (
	InvalidSuggestion = both("INVALID_SUGGESTION", http.StatusBadRequest, "Accept and reject need a suggestion, and accept needs an anchored one.")
)

var (
	MentionInput         = both("MENTION_INPUT", http.StatusBadRequest, "The mentions, their delivery or a reply to it are invalid: for example a target is malformed, repeats or names a person who has not signed in or cannot be mentioned here, there are more than the cap, the delivery is not btw, aside or steer or comes without mentions, a delivery's target is not one of the comment's mentions, or a reply's body is blank.")
	MessageIDInput       = both("MESSAGE_ID_INPUT", http.StatusBadRequest, "The message id in the path is not a whole UUID.")
	MessageInput         = both("MESSAGE_INPUT", http.StatusBadRequest, "The message's target or delivery is refused: for example its delivery is not btw, aside or steer, its body is empty, or follow_up is not true or false.")
	MessageNotFound      = both("MESSAGE_NOT_FOUND", http.StatusNotFound, "The message or its delivery was not found: for example no message the caller can see has the id, the message has no target to deliver to, or it has no delivery attempt of the number the request names.")
	MessageTargetChanged = both("MESSAGE_TARGET_CHANGED", http.StatusConflict, "The message's target changed while its delivery was being recorded. No handler of this build answers it.")
)

var (
	NotAnIssueMessage = both("NOT_AN_ISSUE_MESSAGE", http.StatusConflict, "Only a message on an issue is corrected or deleted, and this one belongs to a conversation.")
)

var (
	PostDeleted = both("POST_DELETED", http.StatusConflict, "The comment or message is deleted.")
)

var (
	// RecoveryUnreadable refuses a request that needs a post a later build wrote with no message
	// side, which this build does not hold: a repeat of a keyed write whose recovery point or stored
	// answer names one, and a session's take or answer of a direct one, with a key or without.
	// Nothing is written, no key keeps the refusal and the connection closes, so the caller sends the
	// request again until a process of that build answers it.
	RecoveryUnreadable = both("RECOVERY_UNREADABLE", http.StatusServiceUnavailable, "The request needs a post a later build wrote that this server does not read: for example a keyed write's recovery point or stored answer names it, or a session replies to or updates delivery of a direct post, with or without a key. Nothing is written, the refusal is not kept under a key, and the connection closes. Send the request again, retaining its key if it has one, until a server that reads the post answers.")
)

var (
	ReplyForbidden = both("REPLY_FORBIDDEN", http.StatusForbidden, "The caller may not answer the delivery attempt: for example it is not an agent session the attempt or its role names, a reply carries neither or both of body and error, a command_outcome answers no accepted command of its own session, or it answers a definition's side question that did not go to it.")
)

var (
	RoleHolderSuperseded = both("ROLE_HOLDER_SUPERSEDED", http.StatusConflict, "Another session has taken over the role and acted for it, so this session's answer is not the role's. Nothing is written.")
)

var (
	RouteChanged = both("ROUTE_CHANGED", http.StatusConflict, "The issue's delivery route changed while the comment was being written; post it again.")
)

var (
	SessionRequired = both("SESSION_REQUIRED", http.StatusBadRequest, "A direct conversation is read as a session in it, and the request names no session.")
)

var (
	ThreadForbidden = both("THREAD_FORBIDDEN", http.StatusForbidden, "The session is not in the direct conversation and did not replace its recipient, or the comment has no issue and no document.")
)

var (
	TurnRequiresAsk = both("TURN_REQUIRES_ASK", http.StatusBadRequest, "turn is only valid on a reply to an ask.")
)

var (
	// UnderInput refuses an under that names no node an ask or a comment of the issue may be
	// written under, and an after (on an ask, a comment or a requirement or check op) that names
	// no node right under that under. A malformed address, a missing node, a deleted post, a node
	// of another issue and a node the writer cannot read get the same words, so the refusal cannot
	// show which.
	UnderInput = both("UNDER_INPUT", http.StatusBadRequest, "An under, after or responds_to names no place in the issue's conversation tree that the caller can read: under no node of the issue, after no node right under under, responds_to no ask or comment right under the same node, and a comment no message; the error says which addresses the member takes, so send one of those.")
)

var (
	DeliveryNotFound             = v2Only("DELIVERY_NOT_FOUND", http.StatusNotFound, "The message has no delivery attempt of the number the path names.")
	NoticeDaemonRequired         = v2Only("NOTICE_DAEMON_REQUIRED", http.StatusForbidden, "Only the credential-proven daemon of the issue's project can post a notice.")
	NoticeArtifactRefusalInvalid = v2Only("NOTICE_ARTIFACT_REFUSAL_INVALID", http.StatusBadRequest, "The notice's artifact_refusal metadata is invalid: it must hold only a valid status and code.")
	NoticeRenderFailed           = v2Only("NOTICE_RENDER_FAILED", http.StatusInternalServerError, "The notice's rendered source still holds a decision block or a delivering party, so the notice is not written.")
)

var (
	AskThread = both("ASK_THREAD", http.StatusConflict, "The comment is in an ask's thread, which is the ask's to follow; the ask's own routes list and change its followers.")

	ThreadRootless = renamed("INVALID_COMMENT", http.StatusConflict, "THREAD_ROOTLESS", "The comment's thread reaches no root comment within the replies the server walks up.")
)
