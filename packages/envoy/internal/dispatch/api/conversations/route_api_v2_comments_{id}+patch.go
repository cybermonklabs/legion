package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{LeftOut: "PUT /api/v2/comments/{id}/body makes the same edit over the body its editor read"},

		Method: http.MethodPatch, Pattern: "/comments/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Edit a comment's body: its author alone (403 " +
			"NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own " +
			"credential - a browser cookie, or a personal token holding the person scope - is that person and names " +
			"nothing. The body it replaces is kept and GET /api/v2/comments/{id}/corrections reads it. The dashboard " +
			"editor also sends blocks (from in UTF-16 code units into the new body) and base_revision, " +
			"the revision GET /api/v2/comments/{id}?include=blocks gave, so each block keeps its id; without them the " +
			"ids follow the text. A comment of a closed issue is edited too, and a deleted one is 409 POST_DELETED. " +
			"Answers the comment with its new words_revision and appends comment.edited. words_revision in the body " +
			"names the revision of the comment's words that the edit was made over, as " +
			"GET /api/v2/issues/{key}/tree?view=conversation or the last edit answered it: where the comment has " +
			"another one now, the edit is 409 NODE_CHANGED with the comment's address in node and its words_revision " +
			"now in current_words_revision, and nothing is written. Without it the edit is written over whatever the " +
			"comment holds; base_revision refuses no edit. 400 INVALID_COMMENT for an empty body, blocks without " +
			"base_revision, or, where base_revision is the comment's current revision, blocks naming an id the comment " +
			"does not hold, naming one twice, or giving a from outside the body, inside a character or out of order " +
			"(blocks sent at another base_revision are not checked, and the ids follow the text), 400 CAP_EXCEEDED " +
			"past a bound. 404 COMMENT_NOT_FOUND for an id no comment has and, before every rule above, for a comment " +
			"the caller may not read: one of a project it does not read, or of an agent's conversation that the " +
			"conversation's rule does not let it read.",
		Handler:  (&Server{Server: s}).editCommentV2,
		Resource: "comments", Kind: routing.KindItem, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: EditCommentInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: displaymodel.EditedComment{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.WordsChangedBody{}}},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, HidesRow: missingCommentV2,
		IDs: V2CommentIDs(),
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadEditedComment(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, CorrectionOfDirectRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, commentDocumentMissingRefusal, core.NotAuthorRefusal, conversationkit.CommentInvalidRefusal, core.ValuePastBoundRefusal,
			conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal, core.DocumentPastSizeBoundRefusal, core.WordsChangedRefusal,
		),
	}
})
