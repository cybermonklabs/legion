package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/evals/{slug}", Auth: authAny,
		Read:        readNoHistoryNoted("The eval's method is read from the project's evals-md document through the document service (evals.Store.Method). " + docsCompactionNote),
		Description: "One eval's versions, newest first, one page {items, total, limit, offset} of the list's item shape, each with charts, the version's declared charts ([] for none), which no list read answers: the newest states the window's values as the list read does (the same window, compare range, repo and freshness, repo held to the list read's bounds), every older version its definition alone; and doc_text, the method the eval's section of the project's evals-md document holds (null where the document holds none). 400 INVALID_QUERY names a malformed key, or a key the route does not take (any but these and the global session parameter), 404 PROJECT_NOT_FOUND an unknown project and EVAL_NOT_FOUND a slug no eval of it holds.",
		Handler:     s.getProjectEval,
		Query:       evalDetailQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: evalDetailResponse{},
			NoETag: "Its freshness.refresher_age_seconds is the seconds from the eval day-row refresher's last pass to " +
				"the clock (evals.RefresherAgeIn, which readEvalValues calls for getProjectEval), so it moves each " +
				"second once a pass has run.",
		},
		OfINFRA979: true,
	}
})
