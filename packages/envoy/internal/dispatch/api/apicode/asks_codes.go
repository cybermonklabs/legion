package apicode

import (
	"net/http"
)

var (
	// AnsweredAskKept refuses a document write by a credential with no person scope that would
	// drop or retype the block of an answered ask (docs.ErrAnsweredAskKept).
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
	// InvalidAskBlock refuses ask content that violates the document's ask-block rules, on
	// a new document or a replacement, including a replacement that repairs [DocSchema].
	InvalidAskBlock = both("INVALID_ASK_BLOCK", http.StatusBadRequest)
	// InvalidAskState refuses an ask list's state that is not all, open or answered.
	InvalidAskState = both("INVALID_ASK_STATE", http.StatusBadRequest)
	// InvalidAskThread refuses an issue's ask list's thread that is neither 1 nor absent.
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
	// RewriteNoModel and DefineNoModel answer a Rewrite and a Define on a deployment that sets no
	// model group for them (DISPATCH_REWRITE_DEFINE_MODEL_*).
	RewriteNoModel = both("REWRITE_NO_MODEL", http.StatusServiceUnavailable)
)

var (
	// RewriteInstructionsTooLong refuses a Rewrite whose instructions pass their bound, before a
	// run starts.
	RewriteInstructionsTooLong = both("REWRITE_INSTRUCTIONS_TOO_LONG", http.StatusBadRequest)
)

var (
	// AskClosed is a first answer to an ask somebody has already answered (transitionAskTx),
	// which /api/v1 answered under a code of its own. /api/v2 answers it as it answers another
	// transition of an answered ask (AskAnswered), so one condition takes one code there (R7).
	AskClosed = renamed("ASK_CLOSED", http.StatusConflict, "ASK_ANSWERED")
)

var (
	// The objects a v2 path names that have no not-found code of their own under /api/v1, each
	// the 404 of a path whose object does not exist (dispatch://INFRA-4071/spec R7). The broker's
	// ids answer the broker's own 404 as one of these. AskNotFound also answers an ask its caller
	// cannot see ([IssueNotFound] says which routes and how).
	AskNotFound = v2Only("ASK_NOT_FOUND", http.StatusNotFound)
)

var (
	// The refusals of PUT /api/v1/asks/{id}/agreement, a person's agree mark on one answer
	// (answer_agreements.go): a route a merge on main added after /api/v2's freeze, which awaits
	// its /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so only /api/v1 answers them until
	// that route lands.
	//
	// AnswerNotFound refuses an answer_event_id that names none of the ask's answers.
	AnswerNotFound = v1Only("ANSWER_NOT_FOUND", http.StatusConflict)
	// AnswerNotCurrent refuses a mark on an answer the ask no longer holds: a person agrees with
	// the answer that stands, and a changed answer is the mark of their disagreement.
	AnswerNotCurrent = v1Only("ANSWER_NOT_CURRENT", http.StatusConflict)
)
