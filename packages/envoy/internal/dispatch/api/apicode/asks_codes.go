package apicode

import (
	"net/http"
)

var (
	AnsweredAskKept = both("ANSWERED_ASK_KEPT", http.StatusConflict)
)

var (
	AskAnswerChanged    = both("ASK_ANSWER_CHANGED", http.StatusConflict)
	AskAnswered         = both("ASK_ANSWERED", http.StatusConflict)
	AskApprovalReview   = both("ASK_APPROVAL_REVIEW", http.StatusConflict)
	AskBlockText        = both("ASK_BLOCK_TEXT", http.StatusBadRequest)
	AskEdited           = both("ASK_EDITED", http.StatusConflict)
	AskIDInput          = both("ASK_ID_INPUT", http.StatusBadRequest)
	AskKindFixed        = both("ASK_KIND_FIXED", http.StatusConflict)
	AskKindInput        = both("ASK_KIND_INPUT", http.StatusBadRequest)
	AskNotDeclinable    = both("ASK_NOT_DECLINABLE", http.StatusConflict)
	AskNotOpen          = both("ASK_NOT_OPEN", http.StatusConflict)
	AskResolved         = both("ASK_RESOLVED", http.StatusConflict)
	AskRevisionRequired = both("ASK_REVISION_REQUIRED", http.StatusBadRequest)
	// AskStateInvalid is a server fault: a transition of an ask whose stored state this build does
	// not know.
	AskStateInvalid = both("ASK_STATE_INVALID", http.StatusInternalServerError)
)

var (
	// AuthorSessionOrProjectConflict refuses a list of open asks that names both author_session
	// and project: it takes exactly one.
	AuthorSessionOrProjectConflict = both("AUTHOR_SESSION_OR_PROJECT_CONFLICT", http.StatusBadRequest)
	// AuthorSessionOrProjectRequired refuses a list of open asks that names neither
	// author_session nor project: it takes exactly one.
	AuthorSessionOrProjectRequired = both("AUTHOR_SESSION_OR_PROJECT_REQUIRED", http.StatusBadRequest)
)

var (
	ExcludeIssueInput = both("EXCLUDE_ISSUE_INPUT", http.StatusBadRequest)
)

var (
	FollowerForbidden = both("FOLLOWER_FORBIDDEN", http.StatusForbidden)
	FollowerInput     = both("FOLLOWER_INPUT", http.StatusBadRequest)
	FollowerNotFound  = both("FOLLOWER_NOT_FOUND", http.StatusNotFound)
)

var (
	InvalidAnswer = both("INVALID_ANSWER", http.StatusBadRequest)
)

var (
	InvalidAsk = both("INVALID_ASK", http.StatusBadRequest)

	InvalidAskBlock  = both("INVALID_ASK_BLOCK", http.StatusBadRequest)
	InvalidAskState  = both("INVALID_ASK_STATE", http.StatusBadRequest)
	InvalidAskThread = both("INVALID_ASK_THREAD", http.StatusBadRequest)
)

var (
	InvalidResolution = both("INVALID_RESOLUTION", http.StatusBadRequest)
)

var (
	NotAnswerer = both("NOT_ANSWERER", http.StatusForbidden)
)

var (
	SnoozeInput = both("SNOOZE_INPUT", http.StatusBadRequest)
)

var (
	RewriteNoModel = both("REWRITE_NO_MODEL", http.StatusServiceUnavailable)
)

var (
	RewriteInstructionsTooLong = both("REWRITE_INSTRUCTIONS_TOO_LONG", http.StatusBadRequest)
)

var (
	AskClosed = renamed("ASK_CLOSED", http.StatusConflict, "ASK_ANSWERED")
)

var (
	AskNotFound = v2Only("ASK_NOT_FOUND", http.StatusNotFound)
)

var (
	AnswerNotFound = v1Only("ANSWER_NOT_FOUND", http.StatusConflict)
	// AnswerNotCurrent refuses a mark on an answer the ask no longer holds: a person agrees with
	// the answer that stands, and a changed answer is the mark of their disagreement.
	AnswerNotCurrent = v1Only("ANSWER_NOT_CURRENT", http.StatusConflict)
)
