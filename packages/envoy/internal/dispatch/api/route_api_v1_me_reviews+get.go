package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/reviews",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightUntilPrivate,
	Description: "The caller's document reviews made without an approval ask, and reviews by a parent architect for issues assigned to the caller. A person's review made through an ask is already in /api/v1/me/answers. Order: recorded time descending, then global event id. Legacy rows without events keep their stored time and review-id tie break. Each row carries the review's id, document, version, state, actor with its recorded act, reason and time, and the document version's ref. An issue-owned row also carries optional project and root, root being the top of the chain of issues the caller sees above the document's issue, a parent it does not see reading as none; parent_issue_key is null where the caller does not see that issue, and root= descends through no issue the caller does not see. A review is listed and counted only while the caller's credential sees its document's project. Optional repeatable project, root issue (including descendants), through_token (yes, no, or a recorded token name), inclusive RFC 3339 since and until. Pages with limit (1-200, default 50) and offset. Response: {rows, total, limit, offset}.",
	Handler:     (*server).listMyReviews,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: myReviewsRead{}, Params: myHistoryQuery{}},
})
