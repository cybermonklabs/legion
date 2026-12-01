package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/evals-layout", Auth: authAny,
		Read:        readNoHistory,
		Description: "The small part of the project's evals list that the Evals tab's boxes are sized from: the page GET /api/v1/projects/{key}/evals answers for the same from, to, compare_from, compare_to, kind, repo, limit and offset, {items, total, limit, offset, window, compare} with no freshness, each eval cut down to its id (<project_key>/<slug>), the definition's slug, name, unit, kind and source, its verdict, and each listed series' series, unit, agg, listed, data_since, via_repository, window, compare, change and narrowed exactly as the list states them, with day_statistics (the sorted ids of the statistics any day of the window states, a null value among them) and compare_stated (null where the list's compare_days is null; else the sorted ids of the statistics some day of the compare range, at an offset from its first day of at least 0 and under the shorter of the two ranges' lengths, holds a value of, the last point of a day counting). ?card=, repeated, names by slug the evals whose primary series (the first marked primary, else the first) the item carries whole in card, the very value the list answers; every other item's card is null: at most 10, each of at most 512 bytes, a slug no eval of the page holds naming nothing. No search and no facet narrows it, so the answer is the list's for the unnarrowed query; the same body is the snapshot of the evals-layout live view. 400 INVALID_QUERY names a malformed key, an empty card, a card past its bound or more than 10 of them, or a key the route does not take (any but those named here), session among them; 404 PROJECT_NOT_FOUND an unknown project.",
		Handler:     s.listProjectEvalLayout,
		Query:       evalLayoutQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: evalLayoutResponse{}},
		OfINFRA979:  true,
	}
})
