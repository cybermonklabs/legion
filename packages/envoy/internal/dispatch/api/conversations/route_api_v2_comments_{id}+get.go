package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/comments/{id}"),
		Description: "Read one comment: its own fields at top level, " +
			"and replies, oldest first. A thread head lists the whole thread. A reply or an ask thread's comment lists " +
			"the replies below it. Read the whole ask thread on GET /api/v2/asks/{id}?include=thread. include=blocks " +
			"adds blocks, the comment's current blocks in body order, " +
			"from and to UTF-16 code units into its stored body; " +
			"a comment whose stored body no block index has read answers indexed false and no blocks, and the read writes nothing. moved_to, where " +
			"the comment became another item by a change of its kind, is the canonical dispatch:// address of the last item " +
			"of that chain of changes, and is absent where the caller may not see that item. An id written " +
			"short - 8 characters or more of the hex digits and hyphens an id starts with - names the one comment that " +
			"carries it (409 ID_AMBIGUOUS where two or more do). 404 COMMENT_NOT_FOUND for an id no comment has.",
		Handler:  (&Server{Server: s}).getCommentV2,
		Resource: "comments", Kind: routing.KindItem, Key: "{id}",
		Query:    commentReadV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: commentReadV2{}},
		IDs:      V2CommentIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, CommentMissingRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal},
	}
})
