package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/results",
	Auth:        authAny,
	Description: "Every result CI jobs wrote for checks of the spec files at ?commit= (40 lowercase hex, else 400 INVALID_QUERY), of ?check= alone when given: {results}, each {id, seq, kind, attestation}, newest first by seq, Dispatch's record order. A results token is refused it.",
	Handler:     (*server).listSpecCheckResults,
	// The successor takes the same query, which R3 of dispatch://INFRA-6278/spec leaves as it is:
	// a client moves to it by the path alone.
	Successor: successorIs(http.MethodGet, "/projects/{key}/spec-check-results"),

	Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: specCheckResults{}, Params: specCheckResultsQuery{},
	},
})
