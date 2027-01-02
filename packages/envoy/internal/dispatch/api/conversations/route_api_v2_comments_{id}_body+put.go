package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{
			Since:   goingapi.Since{Read: "GET /comments/{id}/body", Members: []string{"body"}, Match: true},
			Undo:    goingapi.Undo{Method: http.MethodPut, Pattern: "/comments/{id}/body", Earlier: []string{"body"}},
			Row:     "Rewrite",
			Words:   map[string]string{"body": "comment"},
			Example: "edit my comment so it says Friday",
		},

		Method: http.MethodPut, Pattern: "/comments/{id}/body", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Replace a comment's body with {body, blocks, actor}, blocks and actor optional, " +
			"its author alone (403 NOT_AUTHOR), over the body its editor read: " +
			"If-Match names the ETag GET /api/v2/comments/{id}/body answered. Once the edit holds the comment's owner " +
			"lock it reads the body as that GET would answer it then and compares that answer's ETag, which covers the " +
			"block ids and their index as well as the body, so of two saves made at one ETag only the first is " +
			"written, and a save over a read made before an index of the comment's blocks is refused though the body " +
			"stands: an If-Match naming no ETag of the body the comment holds now - a weak tag names none - is 409 " +
			"PRECONDITION_FAILED, whose message names the ETag it holds, and writes nothing, and a request with no " +
			"If-Match, or with *, is 428 PRECONDITION_REQUIRED. blocks are the ids the editor carried, each block's id " +
			"and where its span starts in body, in UTF-16 code units, in body order, at the revision of the ETag " +
			"If-Match names, as PATCH /api/v1/comments/{id} takes base_revision, " +
			"so each block keeps its id and a link to a block stays on it; without them the ids follow the text. A " +
			"session names itself in actor where its credential proves none; a person's own credential - a browser " +
			"cookie, or a personal token holding the person scope - is that person and names nothing. The body it " +
			"replaces is kept and GET /api/v2/comments/{id}/corrections reads it, and the edit appends comment.edited. " +
			"A comment of a closed issue is edited too, and a deleted one is 409 POST_DELETED. Answers what GET " +
			"/api/v2/comments/{id}/body answers once the edit is written, under its ETag; a body equal to the stored " +
			"one, sent with no blocks or with the comment's current blocks where they start, answers the body as it " +
			"stands and writes nothing. 400 INVALID_COMMENT for an empty body, or blocks naming an id the comment does " +
			"not hold, naming one twice, or giving a from outside the body, inside a character or out of order, 400 " +
			"CAP_EXCEEDED past a bound. 404 COMMENT_NOT_FOUND for an id no comment has and, before every rule above, " +
			"for a comment the caller may not read: one of a project it does not read, or of an agent's conversation " +
			"that the conversation's rule does not let it read. Otherwise this is the edit PATCH " +
			"/api/v2/comments/{id} makes, with its projection of the thread's margin record. " +
			"A process of a build that has no body route answers this method 404 NO_ROUTE.",
		Handler:  (&Server{Server: s}).putCommentBodyV2,
		Resource: "body", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: commentBodyInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: commentBodyV2{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, HidesRow: missingCommentV2,
		IDs: V2CommentIDs(),
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, CorrectionOfDirectRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, commentDocumentMissingRefusal, documentkit.RevisionMissingRefusal, core.NotAuthorRefusal, conversationkit.CommentInvalidRefusal,
			core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal, documentkit.DocumentPreconditionRefusal,
			core.DocumentPastSizeBoundRefusal,
		),
	}
})
