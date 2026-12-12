package api

import (
	"fmt"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/projects/{key}/results"),
		Description: fmt.Sprintf("Every result CI jobs wrote for checks of the spec files at ?commit=, which is "+
			"required and is 40 lowercase hex characters (400 INVALID_QUERY), of ?check= alone when it is given: "+
			"{items, total, limit, offset}, each item {id, seq, commit, check, kind, attestation}, newest first by "+
			"seq, Dispatch's record order. limit %d to %d (default %d) and offset. 404 PROJECT_NOT_FOUND for a "+
			"project that does not exist. A results token writes results and reads none, so it is refused this route "+
			"403 RESULTS_ONLY_TOKEN; a read-only token reads it.", 1, maxListLimit, defaultListLimit),
		Handler:  s.listSpecCheckResultsV2,
		Resource: "spec-check-results", Kind: kindCollection, Key: "{id}",
		Query:    specCheckResultsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[specCheckResultV2]{}},
		Refusals: listRefusals(projectMissingRefusal),
	}
})
