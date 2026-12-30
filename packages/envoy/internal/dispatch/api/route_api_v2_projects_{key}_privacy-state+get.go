package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Caller: callerRule{Kind: callerPrivacyStore},
		Sight: sightPath, PrivacyStoresReach: true,
		Description: "Read the project's current privacy state and revision from the database. " +
			"Only a verified service account listed in DISPATCH_PRIVACY_STORES can read it. " +
			"preparing means that a switch to private has begun and has not ended: the project is hidden already, and a store that holds data of it acknowledges this revision. " +
			"An unlisted service account receives 401 UNAUTHORIZED. " +
			"Every other caller receives 403 PRIVACY_STORE_REQUIRED for every key, whether or not a project holds it.",
		Handler:  s.getProjectPrivacyState,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectPrivacyState{}, NoETag: "A store needs a current privacy answer, not a cached response."},
		Resource: "privacy-state", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, privacyStoreRefusal},
	}
})
