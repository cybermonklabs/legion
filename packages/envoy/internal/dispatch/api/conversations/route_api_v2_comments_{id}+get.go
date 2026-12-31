package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/comments/{id}"), asOfCommentV2AtACut),
		Description: "Read one comment: its own fields at top level, " +
			"and replies, oldest first. A thread head lists the whole thread. A reply or an ask thread's comment lists " +
			"the replies below it. Read the whole ask thread on GET /api/v2/asks/{id}?include=thread. include=blocks " +
			"adds blocks, the comment's current blocks in body order, " +
			"from and to UTF-16 code units into its stored body; " +
			"a comment owed a block index answers indexed false and no blocks, and the read writes nothing. An id written " +
			"short - 8 characters or more of the hex digits and hyphens an id starts with - names the one comment that " +
			"carries it (409 ID_AMBIGUOUS where two or more do). 404 COMMENT_NOT_FOUND for an id no comment has.",
		Handler:  (&Server{Server: s}).getCommentV2,
		Resource: "comments", Kind: core.KindItemForAPI, Key: "{id}",
		Query: commentReadV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: commentReadV2{}},
		IDs:   v2CommentIDs(),
		AbsentFields: slices.Concat(commentFieldsV2(""), commentFieldsV2("/replies/*"), []asof.AbsentField{
			{Pointer: "/anchor_block", Reason: asof.ReasonAnchorBlock},
		}),
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, commentMissingRefusal, core.FormNotServedAtACutRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
