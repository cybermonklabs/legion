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
			"a comment owed a block index answers indexed false and no blocks, and the read writes nothing. An id written " +
			"short - 8 characters or more of the hex digits and hyphens an id starts with - names the one comment that " +
			"carries it (409 ID_AMBIGUOUS where two or more do). 404 COMMENT_NOT_FOUND for an id no comment has. A session that took " +
			"over a role names itself in session and, in delivery_target and delivery_attempt, a try to deliver the comment to that role: " +
			"replaced_session is then the session that the try went to. Only a credential that proves the session gets it, and " +
			"only once the listener confirms the handover; until the try is settled and the handover confirmed the read is 503 ENVOY_UNAVAILABLE. " +
			"On a direct conversation that the session took over, session alone gives replaced_session.",
		Handler:  (&Server{Server: s}).getCommentV2,
		Resource: "comments", Kind: routing.KindItem, Key: "{id}",
		Query:    commentReadV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: commentReadV2{}},
		IDs:      V2CommentIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, CommentMissingRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal},
	}
})
