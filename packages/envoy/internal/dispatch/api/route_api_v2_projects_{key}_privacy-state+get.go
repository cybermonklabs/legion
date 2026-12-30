package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Caller: core.CallerRule{Kind: core.CallerPrivacyStoreForAPI},
		Sight: core.SightPathForAPI, PrivacyStoresReach: true,
		Description: "Read the project's current privacy state and revision from the database. " +
			"Only a verified service account listed in DISPATCH_PRIVACY_STORES can read it. " +
			"preparing means that a switch to private has begun and has not ended: the project is hidden already, and a store that holds data of it acknowledges this revision. " +
			"An unlisted service account receives 401 UNAUTHORIZED. " +
			"Every other caller receives 403 PRIVACY_STORE_REQUIRED for every key, whether or not a project holds it.",
		Handler:  (&server{Server: s}).getProjectPrivacyState,
		Read:     core.ReadNoHistory,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: projectPrivacyState{}, NoETag: "A store needs a current privacy answer, not a cached response."},
		Resource: "privacy-state", Kind: core.KindSingletonForAPI,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal},
	}
})
