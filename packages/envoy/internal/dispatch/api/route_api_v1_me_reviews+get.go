package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method: http.MethodGet,
	//approvalreaders:reads G16
	Pattern:     "/api/v1/me/reviews",
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "The caller's document reviews made without an approval ask, and reviews by a parent architect for issues assigned to the caller. A person's review made through an ask is already in /api/v1/me/answers. Order: recorded time descending, then global event id. Legacy rows without events keep their stored time and review-id tie break. Each row carries the review's id, document, version, state, actor with its recorded act, reason and time, and the document version's ref. An issue-owned row also carries optional project and root. Optional repeatable project, root issue (including descendants), through_token (yes, no, or a recorded token name), inclusive RFC 3339 since and until. Pages with limit (1-200, default 50) and offset. Response: {rows, total, limit, offset}.",
	Handler:     (*server).listMyReviews,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	//approvalreaders:reads G16
	Shape: routeShape{Status: http.StatusOK, Response: myReviewsRead{}, Params: myHistoryQuery{}},
})
