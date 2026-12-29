package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/codegraph-sources", Versions: onlyV2,
		Caller: callerRule{Kind: callerAdmin}, Sight: sightPath, Read: readNoHistory, ProjectOf: projectPathCodegraphOwner,
		Description: "Read the CodeGraph source list and its revision in one scope. Use test=true for the test list.",
		Handler:     s.listCodegraphSources, Resource: "codegraph-sources", Kind: kindSingleton,
		Query: codegraphScopeQuery{}, Shape: routeShape{Status: http.StatusOK, Response: codegraphSourceList{}},
		Refusals: listRefusals(adminRequiredRefusal, projectMissingRefusal),
	}
})
