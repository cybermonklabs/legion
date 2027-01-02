package conversationops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CommentDecisionInput is a decision on the suggestion that a comment holds.
type CommentDecisionInput struct {
	Decision     string                  `json:"decision" required:"true" enum:"accepted,rejected" description:"accepted writes the suggestion's text into the document. rejected leaves the document as it was before the suggestion."`
	Precondition *model.EditPrecondition `json:"precondition" description:"What was read of the document that the suggestion stands in, as GET /api/v2/artifacts/{id} gives it: document is token with include=text, and blocks are the id and the token of blocks with include=blocks. blocks names each block that the suggestion stands in. An accept needs it, and the reject of an insertion. Every other reject neither needs nor compares it. Null is the same as none."`
	Actor        *model.Actor            `json:"actor"`
}

type DecideSuggestionInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body CommentDecisionInput
}

type DecideSuggestionAnswer struct{ Body displaymodel.DecidedComment }

var DecideSuggestion = routing.Declare(Operations, routing.Operation[DecideSuggestionInput, DecideSuggestionAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut, Path: "/comments/{id}/decision",
		Description: "Accept or reject the suggestion that the comment holds, for anybody who reads the comment. accepted writes the " +
			"suggestion's text into the live document, as a version named after the comment. rejected takes the suggestion's mark " +
			"out of the document, and the text of an insertion with it. Both resolve the comment's thread. A session names itself " +
			"in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding " +
			"the person scope - is that person and names nothing. " +
			"An accept, and the reject of an insertion, name in precondition what was read of the document: its token, or the " +
			"id and the token of each block that the suggestion stands in. Without it they are 428 PRECONDITION_REQUIRED; where " +
			"that text has changed since, they are 409 PRECONDITION_FAILED, and current holds the present tokens. Neither writes " +
			"anything. blocks that leave out a block of the suggestion are 400 INVALID_INPUT. The reject of a replacement or of a " +
			"deletion, and of a suggestion tied to no place in a document, needs no precondition and compares none. " +
			"A suggestion that is decided already is looked at first: the same decision from whoever made it, or where nobody is " +
			"recorded for it, is 200 and writes nothing, on a closed issue too. Every other is 409 ALREADY_ACTIONED. " +
			"A comment that holds no suggestion, and the accept of a suggestion tied to no place, are 400 INVALID_INPUT. A " +
			"deleted comment is 410 COMMENT_DELETED, and a closed issue 409 ISSUE_CLOSED. Where the document no longer holds " +
			"the mark, the suggestion is recorded orphaned and the decision is 409 ANCHOR_ORPHANED. An accept whose text the " +
			"document cannot hold there is 400 INVALID_OP and leaves the suggestion open. Where a change made at the same time takes " +
			"the accepted text out of the live document again, the accept is 409 EDIT_LOST_TO_CONCURRENT_CHANGE, or, once the " +
			"version with that text is written, 200 with lost true: the caller then reads the document again. Answers the comment with its " +
			"words_revision and its deliveries. 404 COMMENT_NOT_FOUND for an id no comment has and, before every rule over what " +
			"the comment holds, for a comment the caller may not read.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightPath,
		Resource: "decision", Kind: routing.KindSingleton,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, HidesRow: conversationkit.MissingComment,
		IDs: &routing.IDRoute{Kind: "comment", NotFound: apicode.CommentNotFound},
		Refusals: core.DocumentContentRefusals(core.PlanDocumentWriteRefusals(
			core.ValueInvalidRefusal, core.OwnerBusyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal,
			core.IssueClosedRefusal, core.EditLostRefusal, core.PointerIndexOwedRefusal, core.RetiredDecisionsWrittenRefusal,
			apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound},
			apicode.Refusal{Condition: apicode.CommentWithdrawn, Code: apicode.CommentDeleted},
			apicode.Refusal{Condition: apicode.SuggestionDecided, Code: apicode.AlreadyActioned},
			apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
			apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed},
			apicode.Refusal{Condition: apicode.SuggestionMarkGone, Code: apicode.AnchorOrphaned},
			apicode.Refusal{Condition: apicode.AcceptRefused, Code: apicode.InvalidOp},
		)...),
	},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{
		{Status: http.StatusConflict, Body: core.EditPreconditionError{}},
		{Status: http.StatusConflict, Body: core.EditLostError{}},
	}},
})
