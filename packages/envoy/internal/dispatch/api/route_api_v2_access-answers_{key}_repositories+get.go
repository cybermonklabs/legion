package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access-answers/{key}/repositories", Auth: authBearer, Versions: onlyV2,
		Description: "Read the complete canonical repository set as a verified service account listed in DISPATCH_ACCESS_ACCOUNTS. Closing and private answers include each durable fenced name/id pair. Public answers resolve every issue by the existing repository rule. Names are sorted byte-wise and unique; an unresolved chain fails the whole answer.",
		Handler:     s.getProjectRepositoriesAnswer,
		Resource:    "repositories", Kind: kindSingleton,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectRepositoriesAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
