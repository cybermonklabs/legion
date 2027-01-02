package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/comments/{id}"), asOfCommentV2AtACut),
		Description: "Read one comment: its own fields at top level, " +
			"and replies, oldest first. A thread head lists the whole thread. A reply or an ask thread's comment lists " +
			"the replies below it. Read the whole ask thread on GET /api/v2/asks/{id}?include=thread. include=blocks " +
			"adds blocks, the comment's current blocks in body order, " +
			"from and to UTF-16 code units into its stored body; " +
			"a comment owed a block index answers indexed false and no blocks, and the read writes nothing. An id written " +
			"short - 8 characters or more of the hex digits and hyphens an id starts with - names the one comment that " +
			"carries it (409 ID_AMBIGUOUS where two or more do). With session, delivery_target and " +
			"delivery_attempt, a session that proves itself with a broker token and holds the role that the attempt " +
			"was sent to is also given replaced_session, the session that the attempt reached before the role moved. " +
			"Until the attempt and the move are both recorded, that read is 503 ENVOY_UNAVAILABLE, to be asked again. " +
			"A direct post that the caller reads as the confirmed successor of its session carries that session there too. " +
			"replaced_session is absent for any other caller, for a session of another principal, and where the " +
			"listener is too old to name successors. 404 COMMENT_NOT_FOUND for an id no comment has.",
		Handler:  (&Server{Server: s}).getCommentV2,
		Resource: "comments", Kind: routing.KindItem, Key: "{id}",
		Query: commentReadV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: commentReadV2{}},
		IDs:   V2CommentIDs(),
		AbsentFields: slices.Concat(conversationkit.CommentFieldsV2(""), conversationkit.CommentFieldsV2("/replies/*"), []asof.AbsentField{
			{Pointer: "/anchor_block", Reason: asof.ReasonAnchorBlock},
		}),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, CommentMissingRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal, core.FormNotServedAtACutRefusal},
	}
})
