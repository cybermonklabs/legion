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
	AcceptWithdrawn            = both("ACCEPT_WITHDRAWN", http.StatusConflict)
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
	// CommentHasNoOwner refuses a write of a carried post to a role that no attempt has brought to
	// a session yet, which no session owns (the take of PUT /comments/{id}/deliveries/{attempt}/state).
	CommentHasNoOwner = both("COMMENT_HAS_NO_OWNER", http.StatusConflict)
	// CommentNotDirect is an answer at POST /comments/{id}/direct-replies to a comment an issue or a
	// document owns, which the comment reply route of its version takes.
	CommentNotDirect = both("COMMENT_NOT_DIRECT", http.StatusBadRequest)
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
	DeliveryNotFound             = v2Only("DELIVERY_NOT_FOUND", http.StatusNotFound)
	NoticeDaemonRequired         = v2Only("NOTICE_DAEMON_REQUIRED", http.StatusForbidden)
	NoticeArtifactRefusalInvalid = v2Only("NOTICE_ARTIFACT_REFUSAL_INVALID", http.StatusBadRequest)
	NoticeRenderFailed           = v2Only("NOTICE_RENDER_FAILED", http.StatusInternalServerError)
)

var (
	AskThread = both("ASK_THREAD", http.StatusConflict)

	ThreadRootless = renamed("INVALID_COMMENT", http.StatusConflict, "THREAD_ROOTLESS")
)
