package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type deleteCommentQuery struct {
	WordsRevision *string `query:"words_revision" description:"The words_revision of the comment the delete was made over. Words changed since then are 409 NODE_CHANGED and nothing is deleted."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/comments/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Delete a comment {actor?}: its author alone (403 NOT_AUTHOR). A session names itself in actor " +
			"where its credential proves none; a person's own credential - a browser cookie, or a personal token " +
			"holding the person scope - is that person and names nothing. The comment keeps its row and its place in " +
			"its thread, and a read of it gives deleted_at and deleted_by and no body; the body it held is kept, " +
			"and GET /api/v2/comments/{id}/corrections reads the mark in its place. A suggestion of it still pending " +
			"is rejected out of the document before the body goes, so an insert suggestion's text leaves the document " +
			"with it; the suggestion's replacement text goes from the comment with the body, and the document version " +
			"an accepted suggestion made, which the accept named after the comment's body, is renamed to the change " +
			"it made (its artifact.version event keeps the name it carried); each block is removed with its excerpt " +
			"cleared and the text every revision recorded of it cleared too, the margin mark is projected again with " +
			"no text, and every mention attempt still pending is failed, 'ended by the post's delete', which says " +
			"nothing of whether its frame had already reached the session. A mention attempt its own sender moves " +
			"while the delete is being written is 409 DELETE_CONTENDED with Retry-After: 1 and nothing written: send " +
			"the delete again under a new Idempotency-Key, since the key keeps this 409. A comment of a closed issue " +
			"is deleted too; a second delete is 409 POST_DELETED. " +
			"words_revision names the revision of the comment's words the delete was made over: words changed since " +
			"are 409 NODE_CHANGED with current_words_revision and nothing is deleted. Without it the delete does not " +
			"look at the words. " +
			"Answers the comment as the delete leaves it and appends comment.deleted. A delete of the first comment of the " +
			"thread that holds its issue's check-in removes that check-in and appends check_in.changed (removed), so " +
			"no reminder asks for an answer that the thread no longer takes. 404 COMMENT_NOT_FOUND for an id " +
			"no comment has and, before every rule above, for a comment the caller may not read: one of a project it " +
			"does not read, or of an agent's conversation that the conversation's rule does not let it read.",
		Handler:  (&Server{Server: s}).deleteCommentV2,
		Resource: "comments", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Query: deleteCommentQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: model.Comment{},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: core.EditLostError{}},
				{Status: http.StatusConflict, Body: core.WordsChangedBody{}},
			},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, HidesRow: missingCommentV2,
		IDs: V2CommentIDs(),
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadDeletedComment(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: core.DocumentRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, CorrectionOfDirectRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, commentDocumentMissingRefusal, core.DocumentDeletedRefusal, core.NotAuthorRefusal, core.PostDeletedRefusal, deleteRacedSendRefusal,
			core.EditLostRefusal, core.DocumentPastSizeBoundRefusal, core.WordsChangedRefusal,
		)...),
	}
})
