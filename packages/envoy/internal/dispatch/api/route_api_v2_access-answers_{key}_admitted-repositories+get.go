package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access-answers/{key}/admitted-repositories", Auth: authBearer, Versions: onlyV2,
		Description: "Read exactly {project, repositories}, sorted byte-wise and unique, as a verified service account listed in DISPATCH_ACCESS_ACCOUNTS. Closing and private projects list admitted repositories alone, never open joins. Public projects use the repositories answer's rule. An incomplete ancestry walk or failed database read is 503 DATABASE_UNAVAILABLE with no list. The additional v1 watch permissions do not grant this successor.",
		Handler:     s.getAdmittedRepositories,
		Resource:    "admitted-repositories", Kind: kindSingleton,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: admittedRepositoriesAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
