package answers

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Create records a decision of a person: an answer, a decline, an approval or a request for changes, or the correction of
// each but the decline.
var Create = routing.Declare(Operations, routing.Operation[CreateInput, CreateOutput]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/answers",
		DefaultStatus: http.StatusCreated,
		Description: "Record a decision of a person: an answer to a question, a decline, an approval or a request for changes. " +
			"replaces corrects an earlier decision of the same person; a decline is final.\n\n" +
			"A decision counts for what the person read. expected_edited_at is the question as they read it, and artifacts names each " +
			"document with the version read. Where a document was edited since, also by an edit that is no version yet, an approval and a " +
			"request for changes are 409 REVIEW_VERSION_MOVED, which names the newest version. An approval that Dispatch carried to a later " +
			"version is not corrected: decide on that version without replaces. Where an approval request for a document is open, ask names " +
			"it and artifacts names all of its documents. All reviews of one decision are recorded, or none.\n\n" +
			"Answers 201 the decision as GET /api/v2/answers lists it, without display trees. The same decision sent again by the same " +
			"person while it stands is 200 with that decision, and nothing is written.\n\n" +
			"The decision is the person's own: a token needs the person scope, and the approve scope to approve and to request changes. A " +
			"token that may only approve does these two alone, and the token of a person's pod none.",
	},
	Policy: routing.Policy{
		Resource: "answers", Kind: routing.KindCollection, Key: "{id}", Versions: routing.OnlyV2,
		Caller:      routing.Caller{Kind: routing.CallerThePerson},
		Authorities: []routing.AuthorityRule{reviews("approved"), reviews("changes_requested")},
		ApproveOnly: true,
		Sight:       routing.SightFiltered,
		Scope:       routing.ScopeProjectInBody,
		KeptAnswer:  routing.KeptNoProject,
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
			{Condition: apicode.AskMissing, Code: apicode.AskNotFound},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
			{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired},
			{Condition: apicode.AnswerMissing, Code: apicode.AnswerNotFound},
			{Condition: apicode.NotTheAnswerer, Code: apicode.NotAnswerer},
			{Condition: apicode.AnswerMoved, Code: apicode.AskAnswerChanged},
			{Condition: apicode.AnsweredFirstByAnother, Code: apicode.AskClosed},
			{Condition: apicode.AskResolvedBefore, Code: apicode.AskResolved},
			{Condition: apicode.ApprovalDeclined, Code: apicode.AskNotDeclinable},
			{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			{Condition: apicode.AskWaitsOnAnother, Code: apicode.AskWaitingPersonChanged},
			{Condition: apicode.DecidedRequestMoved, Code: apicode.ApprovalRequestMoved},
			{Condition: apicode.ReviewedVersionMoved, Code: apicode.ReviewVersionMoved},
			{Condition: apicode.SpecFormBroken, Code: apicode.SpecForm},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.TargetMissing, Code: apicode.TargetNotFound},
			{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge},
			{Condition: apicode.ApprovalAnswerWithoutApproveScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ApproveOnlyTokenDecidesElse, Code: apicode.ApproveOnlyToken},
			{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
		},
	},
	Answers: routing.AnswerForm{
		Also:     []routing.StatusBody{{Status: http.StatusOK, Body: GivenAnswer{}}},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: wirekit.SpecFormError{}}},
	},
})

func reviews(outcome string) routing.AuthorityRule {
	return routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartBody, Name: "outcome"}, Value: outcome, Scopes: routing.Scopes{model.ScopeApprove},
	}
}

type CreateInput struct {
	routing.Chain
	Body NewAnswer
}

// CreateOutput has Status 200 where the decision stood already.
type CreateOutput struct {
	Status int
	Body   GivenAnswer
}

// NewAnswer is a decision of a person, with what they read before they made it.
type NewAnswer struct {
	Outcome                 string         `json:"outcome" required:"true" enum:"answered,declined,approved,changes_requested" doc:"What the person decides. A question takes answered and declined, an approval request takes approved and changes_requested."`
	Ask                     *string        `json:"ask" doc:"The whole id of the question or of the approval request. Without it the decision is a review of one document that nobody asked for, and is refused while a request for that document is open."`
	ExpectedEditedAt        *string        `json:"expected_edited_at" doc:"The edited_at of the ask as the person read it, and null for one never edited. Required with ask: leaving it out is not the same as null."`
	ExpectedWaitingOnPerson *string        `json:"expected_waiting_on_person" doc:"The email of a person. The decision counts only while the ask waits on them. With ask alone, and not with replaces: an answered ask waits on nobody."`
	Selected                []string       `json:"selected" doc:"The labels of the chosen options. With answered alone."`
	Text                    *string        `json:"text" maxLength:"32000" doc:"The answer in words, counted in UTF-16 units. With answered alone, and required there without selected."`
	Reason                  *string        `json:"reason" maxLength:"32000" doc:"Why, counted in UTF-16 units. With each outcome but answered, and required with changes_requested."`
	Artifacts               []ReadArtifact `json:"artifacts" doc:"The documents that the person read. Required to approve and to request changes, and left out with replaces. With ask: all that the request names. Without: exactly one."`
	Replaces                *string        `json:"replaces" minLength:"1" doc:"The id of the decision that this one corrects, as GET /api/v2/answers or the 201 of that decision gives it. An answer stays an answer; an approval and a request for changes can each become the other. Send ask with it where that decision was on an ask."`
	Actor                   *model.Actor   `json:"actor" doc:"The session through which the person acts, for a caller with a bearer token."`
}

// ReadArtifact is a document at the version that the person read.
type ReadArtifact struct {
	ID      string `json:"id" required:"true" doc:"The whole id of a document."`
	Version int    `json:"version" required:"true" minimum:"1" doc:"The version read."`
}
