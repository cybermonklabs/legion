package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/reviews",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "The caller's document reviews made without an approval ask, and reviews by a parent architect for issues assigned to the caller. A person's review made through an ask is already in /api/v1/me/answers. Order: recorded time descending, then global event id. Legacy rows without events keep their stored time and review-id tie break. Each row carries the review's id, document, version, state, actor with its recorded act, reason and time, and the document version's ref. An issue-owned row also carries optional project and root. Optional repeatable project, root issue (including descendants), through_token (yes, no, or a recorded token name), inclusive RFC 3339 since and until. Pages with limit (1-200, default 50) and offset. Response: {rows, total, limit, offset}.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listMyReviews(arg0, arg1)
	},
	Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads reviews written by the cut. It reads document metadata, issue ancestry and assignments at the cut before filtering, counting and paging. If the records do not determine the reviews in that window or their assignment, it returns 400 AS_OF_NOT_SERVED."},
	Shape: core.RouteShape{Status: http.StatusOK, Response: core.MyReviewsRead{}, Params: myHistoryQuery{}},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/rows/*/content_sha256", Reason: asof.ReasonReviewHashFill},
		{Pointer: "/rows/*/content_sha256_source", Reason: asof.ReasonReviewHashFill},
	},
})
