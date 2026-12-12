package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/reviews",
	Auth:        authAny,
	Description: "The caller's document reviews made without an approval ask: a review made through an ask is already a row of /api/v1/me/answers, and is not repeated here. Order: recorded time descending, then global event id, as /me/answers orders history. Legacy rows without events keep their stored time and review-id tie break. Each row carries the review's id, its document, version, state, actor with its recorded act, reason and time, and the document version's ref; an issue-owned row also carries optional project and root. Optional repeatable project, root issue (including descendants), through_token (yes, no, or a recorded token name), inclusive RFC 3339 since and until. Pages with limit (1-200, default 50) and offset. Response: {rows, total, limit, offset}.",
	Handler:     (*server).listMyReviews,
	Successor:   successorIs(http.MethodGet, "/me/reviews"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.MyReviewsResponse{}, Params: myHistoryQuery{}},
})
