package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}/corrections", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/comments/{id}/history"), asOfCorrectionsAtACut("comment", "COMMENT_NOT_FOUND")),
		Description: "Every body an edit or a delete of this comment replaced, each with the actor that replaced it " +
			"and the time, beside the comment's own deleted_at and deleted_by, null on " +
			"a comment that stands. Read by whoever reads the comment, which is any authenticated caller. A comment " +
			"nobody edited or deleted answers no item; a delete writes an item of its own, so a comment deleted with no " +
			"edit lists one, and a deleted comment answers every body empty. " +
			postCorrectionsText + " 404 COMMENT_NOT_FOUND for an id no comment has.",
		Handler:  (&Server{Server: s}).listCommentCorrectionsV2,
		Resource: "corrections", Kind: routing.KindLog, Position: correctionPosition,
		Query:        postCorrectionsV2Query{},
		List:         routing.ListBounds{Default: contracts.PostHistoryPageLimit, Max: contracts.PostHistoryPageLimit},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: postCorrectionsV2{}},
		IDs:          V2CommentIDs(),
		AbsentFields: []asof.AbsentField{},
		Refusals:     core.ListRefusals(core.PositionRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, CommentMissingRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal),
	}
})
