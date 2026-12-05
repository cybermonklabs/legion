package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/comments/{id}/body", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "Read a comment's body as its editor edits it: body, the text the comment stores, and blocks, its " +
			"current blocks in body order as GET /api/v2/comments/{id}?include=blocks gives them, from and to UTF-16 " +
			"code units into body (indexed false and no blocks while the comment is owed a block index), both read in " +
			"one snapshot. The answer carries the comment's revision, which blocks.revision holds too, as a strong " +
			"ETag, \"<revision>\": PUT /api/v2/comments/{id}/body takes it in If-Match. A deleted comment's body is " +
			"empty. The read writes nothing. An id written short - 8 characters or more of the hex digits and hyphens " +
			"an id starts with - names the one comment that carries it (409 ID_AMBIGUOUS where two or more do). 404 " +
			"COMMENT_NOT_FOUND for an id no comment has.",
		Handler:  s.getCommentBodyV2,
		Resource: "body", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: commentBodyV2{}},
		IDs:      v2CommentIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, commentMissingRefusal},
	}
})
