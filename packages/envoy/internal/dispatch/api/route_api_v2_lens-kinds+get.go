package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/lens-kinds", Caller: callerRule{Kind: callerNone}, Versions: onlyV2,
		RefusalForm: RefusalProblem,
		Sight:       sightDeployment,
		Read:        s.declaredRead("GET /api/v1/schema/blocks"),
		Description: "The lens catalogue by id: each kind's id, ref, words and sources, as lens_kinds on " +
			"GET /api/v1/schema/blocks. Read from the store on every request, so a new kind needs no restart. " +
			"Dispatch-Trees: 1 adds the words and source texts' display trees. With no limit, reads the whole " +
			"catalogue; limit (1 or more) and offset select a page. Answers {items, total, limit, offset}.",
		Handler: s.listLensKindsV2, Resource: "lens-kinds", Kind: kindCollection,
		Query: lensKindsQuery{}, List: listBounds{Whole: true},
		Shape:    routeShape{Status: http.StatusOK, Response: lensKindsRead{}},
		Refusals: listRefusals(),
	}
})
