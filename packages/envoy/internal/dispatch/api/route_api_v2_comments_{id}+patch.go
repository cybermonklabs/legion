package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/comments/{id}", Auth: authAny, Versions: onlyV2,
		Description: "Edit a comment's body: its author alone (403 " +
			"NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own " +
			"credential - a browser cookie, or a personal token holding the person scope - is that person and names " +
			"nothing. The body it replaces is kept and GET /api/v2/comments/{id}/corrections reads it. base_revision " +
			"is the comment's revision the editor read, the revision GET /api/v2/comments/{id}?include=blocks gave: " +
			"an edit whose base_revision is not the comment's current revision is 409 COMMENT_CHANGED, whose message " +
			"names the current revision, and writes nothing, so of two saves made at one revision only the first is " +
			"written. An edit with no base_revision is taken whatever the revision. The dashboard editor also sends " +
			"blocks (from in UTF-16 code units into the new body) with base_revision, so each block keeps its id; " +
			"without them the ids follow the text. A comment of a closed issue is edited too, and a deleted one is " +
			"409 POST_DELETED. Answers the comment and appends comment.edited. 400 INVALID_COMMENT for an empty body, " +
			"blocks without base_revision, or blocks naming an id the comment does not hold, naming one twice, or " +
			"giving a from outside the body, inside a character or out of order, 400 CAP_EXCEEDED past a bound, 404 " +
			"COMMENT_NOT_FOUND.",
		Handler:  s.editCommentV2,
		Resource: "comments", Kind: kindItem, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: editCommentInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: shapedComment{}},
		Scope: scopeProject, ProjectOf: projectPathComment,
		IDs:    v2CommentIDs(),
		Reread: (*server).rereadComment,
		// The thread's margin record is projected again (projectThreadMark), held to its size bound.
		Refusals: documentRefusals(
			undeclaredKeyRefusal, commentMissingRefusal, notAuthorRefusal, commentInvalidRefusal, valuePastBoundRefusal,
			bodyDecisionBlockRefusal, postDeletedRefusal, commentChangedRefusal, documentPastSizeBoundRefusal,
		),
	}
})
