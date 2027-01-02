package apicode

import (
	"net/http"
)

var (
	AnsweredAskKept = both("ANSWERED_ASK_KEPT", http.StatusConflict, "An agent's write to a document would remove the block of an answered ask, or change that block's type.")
)

var (
	ApprovalRequestMoved    = v2Only("APPROVAL_REQUEST_MOVED", http.StatusConflict, "The approval request is not the one that the decision is about, or it names other documents than the decision. Read the request again and decide on all of its documents.")
	AskAnswerChanged        = both("ASK_ANSWER_CHANGED", http.StatusConflict, "The ask's answer changed after the caller read it. Review the current answer and confirm the change.")
	AskAnswered             = both("ASK_ANSWERED", http.StatusConflict, "The ask is already answered, so it does not move to the state the request names.")
	AskApprovalReview       = both("ASK_APPROVAL_REVIEW", http.StatusConflict, "An approval request's answer is not changed: an approval is a review of a document version, so record a new review on the document.")
	AskBlockText            = both("ASK_BLOCK_TEXT", http.StatusBadRequest, "The ask's question or options cannot be written as the text of its ask block.")
	AskEdited               = both("ASK_EDITED", http.StatusConflict, "The ask's question changed after the caller read it. Review the latest wording and confirm the answer or the decline.")
	AskIDInput              = both("ASK_ID_INPUT", http.StatusBadRequest, "An ask id is malformed: for example an ask id in the path is neither a whole UUID nor a prefix of one of 8 characters or more, or a comment's ask_id is not a full UUID.")
	AskKindFixed            = both("ASK_KIND_FIXED", http.StatusConflict, "An approval request's question and options are Dispatch's own, so they are not edited or rewritten.")
	AskKindInput            = both("ASK_KIND_INPUT", http.StatusBadRequest, "The ask's kind is not question: only the server opens an approval request, and the action kind was removed.")
	AskNotDeclinable        = both("ASK_NOT_DECLINABLE", http.StatusConflict, "An approval request is answered with one of its options; it is not declined.")
	AskNotOpen              = both("ASK_NOT_OPEN", http.StatusConflict, "The ask's state or recipient does not permit this operation: for example it is not open for editing, rewriting or hand-on, it was resolved before a workflow wait was declared, or the declared revision neither waits on a person nor has a matching answer from a person.")
	AskResolved             = both("ASK_RESOLVED", http.StatusConflict, "The ask is already resolved.")
	AskRevisionRequired     = both("ASK_REVISION_REQUIRED", http.StatusBadRequest, "An answer to an ask names no expected_edited_at, the version of the question it answers.")
	AskStateInvalid         = both("ASK_STATE_INVALID", http.StatusInternalServerError, "A server fault: the ask's stored state is one this build does not know.")
	AskWaitingPersonChanged = v2Only("ASK_WAITING_PERSON_CHANGED", http.StatusConflict, "The ask no longer waits for the person the request names.")
)

var (
	AuthorSessionOrProjectConflict = both("AUTHOR_SESSION_OR_PROJECT_CONFLICT", http.StatusBadRequest, "A list of open asks names both author_session and project; it takes exactly one.")
	AuthorSessionOrProjectRequired = both("AUTHOR_SESSION_OR_PROJECT_REQUIRED", http.StatusBadRequest, "A list of open asks names neither author_session nor project; it takes exactly one.")
)

var (
	ExcludeIssueInput = both("EXCLUDE_ISSUE_INPUT", http.StatusBadRequest, "The issue or issues a related read excludes are not issue keys, are not issues of the project, or are more than it takes.")
)

var (
	FollowerForbidden = both("FOLLOWER_FORBIDDEN", http.StatusForbidden, "A session follows or unfollows an ask or a comment thread only for itself; acting for another session needs the person scope.")
	FollowerInput     = both("FOLLOWER_INPUT", http.StatusBadRequest, "The follower session id is missing, is not one literal notification address token, is over 1,024 bytes for a new follower, or is of an agent that what its limited writer says does not reach.")
	FollowerNotFound  = both("FOLLOWER_NOT_FOUND", http.StatusNotFound, "The session does not follow this ask.")
)

var (
	InvalidAnswer = both("INVALID_ANSWER", http.StatusBadRequest, "The answer does not fit the ask: for example more than one option for a single-select ask, a selection that is no option's label or is repeated, an approval answer that is not exactly one of its options, neither an option nor text, or a time that is not an RFC 3339 timestamp.")
)

var (
	InvalidAsk = both("INVALID_ASK", http.StatusBadRequest, "The input of an ask, session move, workflow wait or task wait is invalid: for example an ask's question is empty, an option label is empty or repeated, a hand-on's asked_of is empty, a move's sandbox_uid, session_id, person or generation is invalid, or a wait's id, ask revision, declaration, acknowledgement, reason or deadline is invalid, including a task-wait deadline more than 24 hours ahead.")

	InvalidAskBlock  = both("INVALID_ASK_BLOCK", http.StatusBadRequest, "The document's ask content breaks the rules for ask blocks.")
	InvalidAskState  = both("INVALID_ASK_STATE", http.StatusBadRequest, "An ask list's state is not all, open or answered.")
	InvalidAskThread = both("INVALID_ASK_THREAD", http.StatusBadRequest, "An ask list's thread is neither 1 nor absent.")
)

var (
	InvalidResolution = both("INVALID_RESOLUTION", http.StatusBadRequest, "The resolution of an ask has no reason, a kind other than retracted or resolved, or a reason that begins with the words that mark a retraction the document's settlement wrote.")
)

var (
	NotAnswerer = both("NOT_ANSWERER", http.StatusForbidden, "Only the person who gave the ask's current answer may change it.")
)

var (
	SnoozeInput = both("SNOOZE_INPUT", http.StatusBadRequest, "The snoozed_until time is missing, is not an RFC 3339 timestamp, or is not in the future.")
)

var (
	RewriteNoModel = v2Only("REWRITE_NO_MODEL", http.StatusServiceUnavailable, "This deployment sets no model group for Rewrite and Define, so it does not rewrite a question.")
)

var (
	RewriteInstructionsTooLong = v2Only("REWRITE_INSTRUCTIONS_TOO_LONG", http.StatusBadRequest, "The instructions of a Rewrite hold more characters than their limit, so no rewrite starts.")
)

var (
	AskClosed = renamed("ASK_CLOSED", http.StatusConflict, "ASK_ANSWERED", "Somebody answered the ask before this answer, which names no answer it replaces.")
)

var (
	AskNotFound = v2Only("ASK_NOT_FOUND", http.StatusNotFound, "No ask the caller can see has the id the request names.")
)

var (
	AnswerNotFound = restatused("ANSWER_NOT_FOUND", http.StatusConflict, http.StatusNotFound, "The ask holds no answer the caller can see under the id the request names.")
	// AnswerNotCurrent refuses a mark on an answer the ask no longer holds: a person agrees with
	// the answer that stands, and a changed answer is the mark of their disagreement.
	AnswerNotCurrent = v1Only("ANSWER_NOT_CURRENT", http.StatusConflict)
)
