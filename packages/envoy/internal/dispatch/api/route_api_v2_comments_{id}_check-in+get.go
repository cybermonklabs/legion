package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}/check-in", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read the check-in of the comment thread that holds {id}: check_in, null where the thread has none; " +
			"settings, the issue's prompt and interval, null where the issue has none; and reminders, each reminder Dispatch " +
			"recorded in the thread for any of its check-ins, removed ones too: the newest 200, oldest first. A check-in's " +
			"next_due_at and mark are judged at now, Dispatch's check-in clock. Any reader of the thread may call it. 404 " +
			"COMMENT_NOT_FOUND for an id no comment has, or a comment the caller may not read.",
		Handler:  (&server{Server: s}).getThreadCheckIn,
		Resource: "check-in", Kind: core.KindReportForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: threadCheckInView{}},
		IDs:       v2CommentIDs(),
		NoCommand: "program-only:check-ins",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, commentMissingRefusal},
	}
})
