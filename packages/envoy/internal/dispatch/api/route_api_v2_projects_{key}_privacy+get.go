package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy", Auth: authAny,
		Description: "Read the project's current privacy generation and all current closing and return confirmations. Declared projected-token confirmer subjects may read every project; other credentials read only projects their row-security viewer can see. An invisible or absent project is 404 PROJECT_NOT_FOUND.",
		Handler:     s.getProjectPrivacy, Read: readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectPrivacy{}},
		Resource: "privacy", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
