package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Caller: core.CallerRule{Kind: core.CallerPrivacyStoreForAPI},
		Sight: core.SightPathForAPI, PrivacyStoresReach: true,
		OwnerRules: []store.OwnerRule{store.OwnerManagesProjectPrivacyState},
		Description: "Read the project's current privacy state and revision from the database. " +
			"Only a verified service account listed in DISPATCH_PRIVACY_STORES can read it. " +
			"An unlisted service account receives 401 UNAUTHORIZED. Other callers receive the same 404 as for an unknown project if they cannot see it, and 403 PRIVACY_STORE_REQUIRED if they can.",
		Handler:  (&server{Server: s}).getProjectPrivacyState,
		Read:     core.ReadNoHistory,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: projectPrivacyState{}, NoETag: "A store needs a current privacy answer, not a cached response."},
		Resource: "privacy-state", Kind: core.KindSingletonForAPI,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal},
	}
})
