package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/codegraph-engines", Versions: onlyV2,
		Caller: callerRule{Kind: callerAdmin}, Sight: sightPath, Read: readNoHistory, ProjectOf: projectPathCodegraphOwner,
		Description: "Read the registered CodeGraph engines in one scope. Use test=true for test engines.",
		Handler:     s.listCodegraphEngines, Resource: "codegraph-engines", Kind: kindSingleton,
		Query: codegraphScopeQuery{}, Shape: routeShape{Status: http.StatusOK, Response: codegraphEngineList{}},
		Refusals: listRefusals(adminRequiredRefusal, projectMissingRefusal),
	}
})
