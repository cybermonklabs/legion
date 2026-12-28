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
	// CommentIDInput refuses a comment's {id} in a path that is neither a whole uuid nor a unique
	// prefix of one of 8 characters or more.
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
	// InvalidComment refuses invalid comment input, including a reply_to that cannot identify
	// a comment on the same owner with a valid thread. A reply may target a non-root comment;
	// the server resolves the thread root and separately records the comment it answers.
	// For a reply's quote or occurrence, the message names the field: occurrence requires
	// quote and must be nonnegative; quote requires reply_to_block and must not be empty.
	InvalidComment = both("INVALID_COMMENT", http.StatusBadRequest)
)

var (
	InvalidMessage = both("INVALID_MESSAGE", http.StatusBadRequest)
)

var (
	InvalidSuggestion = both("INVALID_SUGGESTION", http.StatusBadRequest)
)

var (
	MentionInput = both("MENTION_INPUT", http.StatusBadRequest)
	// MessageIDInput refuses a message's {id} in a path that is neither a whole uuid nor a unique
	// prefix of one of 8 characters or more.
	MessageIDInput  = both("MESSAGE_ID_INPUT", http.StatusBadRequest)
	MessageInput    = both("MESSAGE_INPUT", http.StatusBadRequest)
	MessageNotFound = both("MESSAGE_NOT_FOUND", http.StatusNotFound)
	// MessageTargetChanged refuses a message's create or Retry whose target changed while its
	// delivery was being recorded. No route answers it: no request sends its delivery, which the
	// relay sends after the request has answered.
	//
	// It stays declared because /api/v1's record of its codes (testdata/v1-codes.txt) holds it.
	MessageTargetChanged = both("MESSAGE_TARGET_CHANGED", http.StatusConflict)
)

var (
	NotAnIssueMessage = both("NOT_AN_ISSUE_MESSAGE", http.StatusConflict)
)

var (
	PostDeleted = both("POST_DELETED", http.StatusConflict)
)

var (
	// QueuedOnBus is the queued-messages test hook's read on a process that publishes a queued
	// message to NATS, where the stream holds it (#4088).
	QueuedOnBus = both("QUEUED_ON_BUS", http.StatusNotFound)
)

var (
	// RecoveryUnreadable refuses a repeat of a keyed write whose recovery point names a post this
	// build does not hold, one a later build wrote with no message side. Nothing is written and the
	// key keeps no answer, so the caller asks again under the same key until a process of that
	// build answers it.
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
	DeliveryNotFound = v2Only("DELIVERY_NOT_FOUND", http.StatusNotFound)
)

var (
	// The refusals of a comment thread's followers routes (thread_followers.go): the follow and
	// the leave, PUT and DELETE /api/v1/comments/{id}/followers/{session_id}, which await their
	// /api/v2 routes (testdata/v1-awaiting-v2-routes.txt), and the list, GET
	// /comments/{id}/followers, which both versions serve.
	//
	// AskThread refuses a comment in an ask's thread, which is the ask's to follow and whose
	// followers the ask's routes list.
	AskThread = both("ASK_THREAD", http.StatusConflict)

	// ThreadRootless refuses a comment whose thread reaches no root comment within the replies the
	// outbox walks up (threadreach.MaxDepth), which /api/v1 answers under the comment's code at
	// 409 and /api/v2 under its own.
	ThreadRootless = renamed("INVALID_COMMENT", http.StatusConflict, "THREAD_ROOTLESS")
)
