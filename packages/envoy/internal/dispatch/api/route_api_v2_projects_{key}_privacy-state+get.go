package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Auth: authAny, ServiceAccounts: ServiceListPrivacyStores, ProjectOf: projectPathProject,
		Sight: SightPath, PrivacyStoresReach: true,
		Description: "Read the project's current privacy state and revision from the database. " +
			"Only a verified service account listed in DISPATCH_PRIVACY_STORES can read it. " +
			"An unlisted service account receives 401 UNAUTHORIZED. Other callers receive the same 404 as for an unknown project if they cannot see it, and 403 PRIVACY_STORE_REQUIRED if they can.",
		Handler:  s.getProjectPrivacyState,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectPrivacyState{}, NoETag: "A store needs a current privacy answer, not a cached response."},
		Resource: "privacy-state", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, privacyStoreRefusal},
	}
})
