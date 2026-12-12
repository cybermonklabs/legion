package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/comments/{id}", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/comments/{id}"), "At a cut the route reads the comment and its replies as they stood at the cut. "+
			"A comment made after the cut is 404 COMMENT_NOT_FOUND. "+asOfDeletedCommentAtACut, "include=blocks"),
		Description: "Read one comment: its own fields at top level, and replies, oldest first. A thread head " +
			"lists the whole thread. A reply or an ask thread's comment lists the replies below it. Read the whole " +
			"ask thread on GET /api/v2/asks/{id}?include=thread. A comment read or event has reply_block when the " +
			"reply names a comment block or an ask part; otherwise reply_block is null. Its fields include node, " +
			"ref, block_id, text and removed. text is an excerpt limited to " + strconv.Itoa(refs.BlockExcerptRunes) +
			" characters that ends before any reference crossing the cut. If the block is no longer in the current " +
			"revision, removed is true and text is its last excerpt. reply_block includes the stored quote and " +
			"occurrence when the reply quotes the block. If the answered post is deleted, new reads and events " +
			"omit quote and occurrence and set reply_block.deleted_at; event payloads written before that deletion " +
			"keep their excerpt and quote fields, while a reply's own delete event omits them. include=blocks adds " +
			"blocks, the comment's current blocks in body order, from and to UTF-16 code units into its stored " +
			"body; a comment owed a block index answers indexed false and no blocks, and the read writes nothing. " +
			"An id written short - 8 characters or more of the hex digits and hyphens an id starts with - names " +
			"the one comment that carries it (409 ID_AMBIGUOUS where two or more do). 404 COMMENT_NOT_FOUND for an " +
			"id no comment has.",
		Handler:  s.getCommentV2,
		Resource: "comments", Kind: kindItem, Key: "{id}",
		Query:    commentReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: commentReadV2{}},
		IDs:      v2CommentIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, commentMissingRefusal},
	}
})
