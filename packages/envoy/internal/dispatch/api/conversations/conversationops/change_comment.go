package conversationops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CommentEditInput is a new text for a comment.
type CommentEditInput struct {
	Body          *string              `json:"body" description:"The comment's new text. A request without it is refused."`
	WordsRevision *string              `json:"words_revision" description:"The words_revision of the text that the edit was made over. Where the comment has another one now, the edit is refused. Null writes over whatever the comment holds. An edit needs this or base_revision."`
	BaseRevision  *int                 `json:"base_revision" description:"The same revision as a number, blocks.revision of the read. blocks need it. Null is as in words_revision."`
	Blocks        []itemblocks.Carried `json:"blocks" description:"Where each block that the edit keeps starts in the new text, in UTF-16 code units, so that the block keeps its id and the links to it. Without them the ids follow the text."`
	Actor         *model.Actor         `json:"actor"`
}

type EditCommentInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body CommentEditInput
}

type DeleteCommentInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *core.ActorInput
}

type CommentAnswer struct{ Body displaymodel.CommentItem }

var commentChangePolicy = routing.Policy{
	Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightPath,
	Resource: "comments", Kind: routing.KindItem, Key: "{id}",
	Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, HidesRow: conversationkit.MissingComment,
	IDs: &routing.IDRoute{Kind: "comment", NotFound: apicode.CommentNotFound},
}

func commentChange(refusals ...apicode.Refusal) routing.Policy {
	policy := commentChangePolicy
	policy.Refusals = core.DocumentRefusals(append(refusals,
		core.OwnerBusyRefusal, core.DocumentMissingRefusal, core.NotAuthorRefusal, core.DocumentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound},
	)...)
	return policy
}

var EditComment = routing.Declare(Operations, routing.Operation[EditCommentInput, CommentAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch, Path: "/comments/{id}",
		Description: "Write a new text into a comment, for its author alone (403 NOT_AUTHOR), on a closed issue too. The text that it " +
			"replaces is kept, and GET /api/v2/comments/{id}/corrections reads it. A session names itself in actor where its " +
			"credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is " +
			"that person and names nothing. " +
			"The edit names the text that it replaces: words_revision, or base_revision with the blocks that keep their ids, as " +
			"the comment was read. Where the comment has another revision now, the edit is 409 PRECONDITION_FAILED, and current " +
			"holds that one. An edit that sends neither member, and blocks without the number in base_revision, are 428 " +
			"PRECONDITION_REQUIRED. Neither writes anything. null in place of the revision writes over whatever the comment holds. " +
			"The same text again from its author is 200 and writes nothing. " +
			"An empty text, blocks that do not fit it, and a text that asks a question in a decision block are 400 INVALID_INPUT, with " +
			"the member; a text past a bound is 400 CAP_EXCEEDED. A deleted comment is 410 COMMENT_DELETED. Where the document that " +
			"the comment marks is missing, the edit is 404 ARTIFACT_NOT_FOUND. Answers the comment with its words_revision and its " +
			"deliveries, among them those to whoever the new text names, and appends comment.edited. 404 COMMENT_NOT_FOUND for an " +
			"id no comment has and, before every rule over what the comment holds, for a comment the caller may not read.",
	},
	Policy: commentChange(
		core.ValueInvalidRefusal, core.ValuePastBoundRefusal,
		apicode.Refusal{Condition: apicode.CommentWithdrawn, Code: apicode.CommentDeleted},
		apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
		apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed},
	),
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.CommentMovedBody{}}}},
})

var DeleteComment = routing.Declare(Operations, routing.Operation[DeleteCommentInput, CommentAnswer]{
	Huma: huma.Operation{
		Method: http.MethodDelete, Path: "/comments/{id}",
		Description: "Delete a comment, for its author alone (403 NOT_AUTHOR), on a closed issue too. A session names itself in actor " +
			"where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person " +
			"scope - is that person and names nothing. The comment keeps its row and its place in its thread, and a read of it gives " +
			"deleted_at and deleted_by and no body. GET /api/v2/comments/{id}/corrections reads the mark in the place of the text. " +
			"A suggestion of it that is still open is rejected out of the document before the text goes, so the text of an " +
			"insertion leaves the document with it. The document version that an accepted suggestion made, which the accept named " +
			"after the comment's text, is renamed to the change that it made; its artifact.version event keeps the name it carried. " +
			"Each block is removed with its excerpt and the text that every revision recorded of it. Every delivery still pending is " +
			"failed, 'ended by the post's delete', which says nothing of whether the text had already reached the session. A " +
			"delivery that its own sender moves while the delete is written is 409 DELETE_CONTENDED with Retry-After: 1, and " +
			"nothing is written: send the delete again under a new Idempotency-Key, since the key keeps this 409. " +
			"The author's second delete is 200 with the comment as it stands, and writes nothing. Where the document that the " +
			"comment marks is missing, the delete is 404 ARTIFACT_NOT_FOUND. Answers what is left of the comment, with its " +
			"deliveries, and appends comment.deleted. The delete of the first comment of the thread that holds its issue's check-in " +
			"removes that check-in and appends check_in.changed (removed). 404 COMMENT_NOT_FOUND for an id no comment has and, " +
			"before every rule over what the comment holds, for a comment the caller may not read.",
	},
	Policy: commentChange(core.PlanDocumentWriteRefusals(
		core.ValueInvalidRefusal, core.DocumentDeletedRefusal, core.EditLostRefusal,
		apicode.Refusal{Condition: apicode.DeleteRacedSend, Code: apicode.DeleteContended},
	)...),
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.EditLostError{}}}},
})
