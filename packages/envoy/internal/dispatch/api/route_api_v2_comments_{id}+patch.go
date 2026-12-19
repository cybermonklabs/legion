package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/comments/{id}", Auth: authAny, Versions: onlyV2,
		Description: "Edit a comment's body: its author alone (403 " +
			"NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own " +
			"credential - a browser cookie, or a personal token holding the person scope - is that person and names " +
			"nothing. The body it replaces is kept and GET /api/v2/comments/{id}/corrections reads it. The dashboard " +
			"editor also sends blocks (from in UTF-16 code units into the new body) and base_revision, " +
			"the revision GET /api/v2/comments/{id}?include=blocks gave, so each block keeps its id; without them the " +
			"ids follow the text. A comment of a closed issue is edited too, and a deleted one is 409 POST_DELETED. " +
			"PATCH /api/v2/comments/{id} holds the edit to no revision and overwrites whatever the comment holds; " +
			"it is not the conditional body editor (PUT /api/v2/comments/{id}/body holds the edit to the body the " +
			"editor read). Answers the comment and appends comment.edited. " +
			fmt.Sprintf("An edit that increases a margin record past %s or the entire document margin past %s ",
				docs.MaxMarginRecordSizeText(), docs.MaxMarginSizeText()) +
			"returns 413 CAP_EXCEEDED. 400 INVALID_COMMENT for an empty body, blocks without base_revision, or, " +
			"where base_revision is the comment's current revision, blocks naming a nonexistent or repeated block " +
			"ID, or giving a from outside the body, inside a character or out of order. The refusal names the " +
			"field. If base_revision is stale or blocks is absent, block IDs follow the text instead. 400 CAP_EXCEEDED past " +
			"a body bound, 404 COMMENT_NOT_FOUND.",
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
			bodyDecisionBlockRefusal, postDeletedRefusal, documentPastSizeBoundRefusal,
		),
	}
})
