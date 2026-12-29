package apicode

import (
	"net/http"
)

var (
	AcceptAlreadyAccepted      = both("ACCEPT_ALREADY_ACCEPTED", http.StatusConflict)
	AcceptFailed               = both("ACCEPT_FAILED", http.StatusConflict)
	AcceptForbidden            = both("ACCEPT_FORBIDDEN", http.StatusForbidden)
	AcceptNotAsideOrSteer      = both("ACCEPT_NOT_ASIDE_OR_STEER", http.StatusConflict)
	AcceptNotDirect            = both("ACCEPT_NOT_DIRECT", http.StatusConflict)
	AcceptNotRequestedByAuthor = both("ACCEPT_NOT_REQUESTED_BY_AUTHOR", http.StatusConflict)
	AcceptNotRequestedByPerson = both("ACCEPT_NOT_REQUESTED_BY_PERSON", http.StatusConflict)
	AcceptNotWrittenByPerson   = both("ACCEPT_NOT_WRITTEN_BY_PERSON", http.StatusConflict)
	AcceptStale                = both("ACCEPT_STALE", http.StatusConflict)
	AcceptSuperseded           = both("ACCEPT_SUPERSEDED", http.StatusConflict)
	AcceptWrittenByAgent       = both("ACCEPT_WRITTEN_BY_AGENT", http.StatusConflict)
)

var (
	AlreadyActioned = both("ALREADY_ACTIONED", http.StatusConflict)
)

var (
	BroadcastEmpty    = both("BROADCAST_EMPTY", http.StatusBadRequest)
	BroadcastInput    = both("BROADCAST_INPUT", http.StatusBadRequest)
	BroadcastNotFound = both("BROADCAST_NOT_FOUND", http.StatusNotFound)
)

var (
	CommentIDInput  = both("COMMENT_ID_INPUT", http.StatusBadRequest)
	CommentNotFound = both("COMMENT_NOT_FOUND", http.StatusNotFound)
)

var (
	DecisionBlockInBody = both("DECISION_BLOCK_IN_BODY", http.StatusBadRequest)
)

var (
	DeleteContended = both("DELETE_CONTENDED", http.StatusConflict)
)

var (
	InvalidComment = both("INVALID_COMMENT", http.StatusBadRequest)
)

var (
	InvalidMessage = both("INVALID_MESSAGE", http.StatusBadRequest)
)

var (
	InvalidSuggestion = both("INVALID_SUGGESTION", http.StatusBadRequest)
)

var (
	MentionInput         = both("MENTION_INPUT", http.StatusBadRequest)
	MessageIDInput       = both("MESSAGE_ID_INPUT", http.StatusBadRequest)
	MessageInput         = both("MESSAGE_INPUT", http.StatusBadRequest)
	MessageNotFound      = both("MESSAGE_NOT_FOUND", http.StatusNotFound)
	MessageTargetChanged = both("MESSAGE_TARGET_CHANGED", http.StatusConflict)
)

var (
	NotAnIssueMessage = both("NOT_AN_ISSUE_MESSAGE", http.StatusConflict)
)

var (
	PostDeleted = both("POST_DELETED", http.StatusConflict)
)

var (
	QueuedOnBus = both("QUEUED_ON_BUS", http.StatusNotFound)
)

var (
	// RecoveryUnreadable refuses a request that needs a post a later build wrote with no message
	// side, which this build does not hold: a repeat of a keyed write whose recovery point or stored
	// answer names one, and a session's take or answer of a direct one, with a key or without.
	// Nothing is written, no key keeps the refusal and the connection closes, so the caller sends the
	// request again until a process of that build answers it.
	RecoveryUnreadable = both("RECOVERY_UNREADABLE", http.StatusServiceUnavailable)
)

var (
	ReplyForbidden = both("REPLY_FORBIDDEN", http.StatusForbidden)
)

var (
	RouteChanged = both("ROUTE_CHANGED", http.StatusConflict)
)

var (
	SessionRequired = both("SESSION_REQUIRED", http.StatusBadRequest)
)

var (
	ThreadForbidden = both("THREAD_FORBIDDEN", http.StatusForbidden)
)

var (
	TurnRequiresAsk = both("TURN_REQUIRES_ASK", http.StatusBadRequest)
)

var (
	// UnderInput refuses an under that names no node an ask or a comment of the issue may be
	// written under, and an after (on an ask, a comment or a requirement or check op) that names
	// no node right under that under. A malformed address, a missing node, a deleted post, a node
	// of another issue and a node the writer cannot read get the same words, so the refusal cannot
	// show which.
	UnderInput = both("UNDER_INPUT", http.StatusBadRequest)
)

var (
	DeliveryNotFound             = v2Only("DELIVERY_NOT_FOUND", http.StatusNotFound)
	NoticeDaemonRequired         = v2Only("NOTICE_DAEMON_REQUIRED", http.StatusForbidden)
	NoticeArtifactRefusalInvalid = v2Only("NOTICE_ARTIFACT_REFUSAL_INVALID", http.StatusBadRequest)
	NoticeRenderFailed           = v2Only("NOTICE_RENDER_FAILED", http.StatusInternalServerError)
)

var (
	AskThread = both("ASK_THREAD", http.StatusConflict)

	ThreadRootless = renamed("INVALID_COMMENT", http.StatusConflict, "THREAD_ROOTLESS")
)
