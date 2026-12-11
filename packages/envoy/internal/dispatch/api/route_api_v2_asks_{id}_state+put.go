package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/roleholder"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/asks/{id}/state", Auth: authAny, Versions: onlyV2,
		Description: "Move an ask to a state, its body by state. " +
			"state: answered answers an open ask with selected options and/or text, or replaces your own answer " +
			"with expected_answer_at set to its current at. It needs the person scope, and the approve scope for " +
			"an approval request. expected_edited_at is the edited_at of the wording answered, null for one never " +
			"edited (absent is 400 ASK_REVISION_REQUIRED, stale is 409 ASK_EDITED; a new document version moves an " +
			"open approval request to that version, so read the new request before answering again). A stale " +
			"expected_answer_at or one sent for an open ask is 409 ASK_ANSWER_CHANGED, another person's replacement " +
			"is 403 NOT_ANSWERER, and replacing an approval answer is 409 ASK_APPROVAL_REVIEW. A replacement emits " +
			"ask.answered with previous_answer. Trimmed text supplied with Request changes becomes changes_reason " +
			"on the review and goes to the author, while Dispatch keeps the full answer on the ask. An Approve of " +
			"an approval request runs the form check and returns 409 SPEC_FORM when a text of a covered document " +
			"breaks the form of The Spec (DISPATCH_SPEC_ROOTS), its body naming each text and its rule; the form " +
			"check does not judge a request for changes. While an older build still needs answer words on a block, " +
			"a replacement without text clears the old answer attribute, and Dispatch omits words and selected " +
			fmt.Sprintf("labels if they would grow stored Markdown past %d MiB or %s weighted elements (state, ",
				pmdoc.MaxDocumentBytes>>20, routeDescriptionNumbers.Sprintf("%d", pmdoc.MaxDocumentElements)) +
			"answerer and time remain and do not count toward that check). A single-build fleet stores no answer " +
			"words on the block. If a block returns, settlement can restore its answer; during a mixed-version " +
			"rollout, settlement tests returned answers in document order and keeps words and labels only on the " +
			"ask when adding them to the block would exceed a document limit and make the document bigger, while " +
			"the block still states who answered and when. Dispatch reads party references in answer text in text " +
			"order: ask.answered reaches whoever asked, each follower, and each agent and role the text names, " +
			"recorded in named_targets (each session:<id> or role:<token> once, absent when none qualifies; " +
			"references inside code name nobody, named persons are not told, unroutable references are ignored, " +
			"and named parties are neither capped nor refused). The outbox sends to each named session's topic, " +
			"forwards role copies to the role holder (delivering one copy if a session also asked or follows), " +
			"records publication in published_destinations, and retries failed sends with backoff. For an unheld " +
			fmt.Sprintf("role, the outbox can keep a copy for the next claimant for %s at a time, at most %s, ",
				countInWords(wholeDurationUnits(roleholder.KeptRoleWindow, time.Hour), "hour"),
				countInWords(roleholder.MaxRoleKeeps, "time")) +
			"before recording role.undelivered; if the holder is unresponsive, delivery stays pending until it " +
			"responds. A replacement answer notifies the parties its new text names. An approve-only token's " +
			"answer, an approval from the review route, a settlement restore or a carried approval does not record " +
			"named_targets. " +
			"state: resolved or retracted closes an open ask without answering it and requires a nonempty reason. " +
			"A blank reason returns 400 INVALID_RESOLUTION. withdrawn is written only by issue closure, and " +
			"declined by state: declined. A bearer names its session in actor. An approval request is closed only by " +
			"the session that asked for it or a credential holding the person scope (any other session is 403 " +
			"NOT_AUTHOR), and any other ask by any caller. The approval-author check runs inside the close " +
			"transaction after its state checks, so an already-closed ask returns its state conflict to every " +
			"caller and a refused close leaves an approval request open in the person's Inbox. For a block ask, " +
			"resolving or retracting updates the stored block state without applying document growth limits, so an " +
			"oversized document does not prevent resolution. A reason starting with removed from the document in " +
			"version returns 400 INVALID_RESOLUTION because that prefix is reserved for a settlement retraction " +
			"that settlement can undo when the block returns. " +
			"state: declined declines an open ask (the person scope), with optional reason and optional actor " +
			"(a personal token can use actor to identify an acting session the credential does not prove). " +
			"Dispatch trims reason and measures it in UTF-16 units: a reason longer than the " +
			routeDescriptionNumbers.Sprintf("%d-unit ask.resolved event body limit returns 400 CAP_EXCEEDED ",
				contracts.DispatchEventBodyMax) +
			"and writes nothing (see GET /api/v2/limit-set). On the ask's resolution, reason contains only the " +
			"person's note while dispatch_words contains Dispatch's instructions to the asking agent (decide " +
			"without an answer, ask again only if the facts change and record any assumptions). A decline reason " +
			"may start with the settlement-retraction prefix because a decline is not a retraction. A block ask " +
			"records its resolved state on the block without checking document growth. Checked under the owner " +
			"lock, declining an approval request is 409 ASK_NOT_DECLINABLE. The full resolution reaches followers " +
			"in ask.resolved; a later question on the issue can return declined_asks in its advice; and GET " +
			"/api/v2/agents/{session_id}/answers shows declined_your_ask to the asking session and followers, and " +
			"declined_an_ask without dispatch_words to other sessions that received the decline. " +
			"A block ask's block records its state on every transition. A body equal to the ask's present state " +
			"and fields, from the caller who set them, answers 200 and writes nothing; otherwise, a first answer " +
			"to an answered ask is 409 ASK_CLOSED, a resolve, retraction or decline of an answered ask is 409 " +
			"ASK_ANSWERED, and a state write on a resolved ask is 409 ASK_RESOLVED. An approve-only token (the " +
			"secrets broker's proxy for a person's approvals) may send state: answered of an approval request and " +
			"no other declared state: its answer of any other ask, a saved answer under an Idempotency-Key and a " +
			"repeat of the person's own answer included, and each other declared state (resolved, retracted, " +
			"declined) are 403 APPROVE_ONLY_TOKEN. Answers the ask as GET /api/v2/asks/{id} reads it. 400 " +
			"STATE_INVALID for an undeclared state, 400 INVALID_ANSWER, 400 REASON_REQUIRED (an approval's Request " +
			"changes with no text), 400 INVALID_RESOLUTION or CAP_EXCEEDED for a refused body, 409 ISSUE_CLOSED on " +
			"a closed issue, 404 ASK_NOT_FOUND. " +
			specWriterDocumentText("a retraction or a resolution of a block ask whose block, or a copy of it, is in its "+
				"spec or Verification document,"),
		Handler:  s.putAskStateV2,
		Resource: "state", Kind: kindState,
		Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
			"answered":  answerAskStateInput{},
			"resolved":  resolveAskStateInput{},
			"retracted": resolveAskStateInput{},
			"declined":  declineAskStateInput{},
		}},
		Shape: routeShape{
			Status: http.StatusOK, Response: askWriteV2{},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}},
		},
		Authorities: []authorityRule{askAnsweredAuthority, askDeclinedAuthority},
		Scope:       scopeProject, ProjectOf: projectPathAsk,
		IDs: v2AskIDs(),
		// A block ask's state is written into its block (docs.KeepAskBlockInStep, docs.SettleCopiesOf).
		Refusals: documentRefusals(
			undeclaredKeyRefusal, askMissingRefusal, notAuthorRefusal, issueClosedRefusal, valuePastBoundRefusal,
			askBlockMissingRefusal,
			apicode.Refusal{Condition: apicode.AskAnsweredBefore, Code: apicode.AskAnswered},
			apicode.Refusal{Condition: apicode.AnsweredFirstByAnother, Code: apicode.AskClosed},
			apicode.Refusal{Condition: apicode.AskResolvedBefore, Code: apicode.AskResolved},
			apicode.Refusal{Condition: apicode.AnswerMoved, Code: apicode.AskAnswerChanged},
			apicode.Refusal{Condition: apicode.ApprovalAnsweredBefore, Code: apicode.AskApprovalReview},
			apicode.Refusal{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			apicode.Refusal{Condition: apicode.ApprovalDeclined, Code: apicode.AskNotDeclinable},
			apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.AskRevisionRequired},
			apicode.Refusal{Condition: apicode.AnswerInvalid, Code: apicode.InvalidAnswer},
			apicode.Refusal{Condition: apicode.ResolutionInvalid, Code: apicode.InvalidResolution},
			apicode.Refusal{Condition: apicode.NotTheAnswerer, Code: apicode.NotAnswerer},
			reasonMissingRefusal,
			specWriterNotArchitectRefusal,
			specFormBrokenRefusal,
		),
	}
})
