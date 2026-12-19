package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/reviews", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/me/reviews"),
		Description: "The caller's cross-project direct document reviews. Needs the person scope. " +
			"Only reviews whose recorded user actor names the caller are listed, including recorded acts for that person. " +
			"Every item has kind person. Other people's reviews, plan reviews and reviews through approval asks are excluded. " +
			"Approval asks belong to /api/v2/me/answers instead. " +
			"Each item retains every recorded review field and null, including actor and act, reason, time and content digests. " +
			"version is the stored review version, while carries_version names the carried approval version or is null. " +
			"The document has id, project, slug and name. ref pins the stored review version. " +
			"Issue-owned documents also carry optional project and whole-tree root. " +
			"Order is coalesce(event.created_at, review.created_at) descending, global event id descending with nulls last, " +
			"then review id descending. Legacy reviews without events retain their stored time and id tie break. " +
			historyV2Description,
		Handler:  s.listMyReviewsV2,
		Resource: "reviews", Kind: kindCollection, TimeFields: []string{"created_at"},
		Query:        historyV2Query{},
		Shape:        routeShape{Status: http.StatusOK, Response: page[model.MyReviewRow]{}},
		List:         listBounds{Default: myAnswersDefaultLimit, Max: myAnswersMaxLimit},
		OAuthScopes:  v2PersonScope,
		CrossProject: true,
		Refusals:     listRefusals(),
	}
})
