package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}/body", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "Read a comment's body, the singleton under the comment that the dashboard editor reads and saves: " +
			"id, the comment's id; body, the text it stores; " +
			"indexed, whether its blocks are indexed from that body (false, with no blocks, while the comment is owed a " +
			"block index); and blocks, its current blocks in body order, each its id, from and to, UTF-16 code units " +
			"into body, and text, the body's from to to. All are read in one statement, and the answer holds no " +
			"embedding state, graph node, ref or changed time, which GET /api/v2/comments/{id}?include=blocks answers. " +
			"It carries a strong ETag of what the comment stores, \"<revision>-<digest>\": the comment's revision it was read " +
			"at, then the hex SHA-256 of the id, the body, indexed and each block's id, from and to. The tag is one for " +
			"every content coding, PUT /api/v2/comments/{id}/body takes it in If-Match, and an If-None-Match naming it " +
			"answers 304 with no body. With Dispatch-Trees: 1 the answer also holds body_tree and each block's " +
			"text_tree, which the tag does not cover, so that read carries the same ETag and never answers 304. " +
			"An edit and a delete each change the tag, and so does a change of indexed or of the " +
			"blocks while the revision stands, as when rebuild-refs owes the comment its block index and the index " +
			"that settles it gives the blocks back. A deleted comment's body " +
			"is empty. The read writes nothing. An id written short - 8 characters or more of the hex digits and " +
			"hyphens an id starts with - names the one comment that carries it (409 ID_AMBIGUOUS where two or more " +
			"do). 404 COMMENT_NOT_FOUND for an id no comment has. A process of a build that has no body route " +
			"answers this method 404 NO_ROUTE.",
		Handler:  (&Server{Server: s}).getCommentBodyV2,
		Resource: "body", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: commentBodyV2{}},
		IDs:      V2CommentIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, CommentMissingRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal},
	}
})
