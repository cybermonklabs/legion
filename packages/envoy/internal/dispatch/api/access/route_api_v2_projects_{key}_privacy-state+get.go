package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Caller: core.CallerRule{Kind: core.CallerPrivacyStoreForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, PrivacyStoresReach: true,
		Description: "Read the project's current privacy state and revision from the database. " +
			"Only a verified service account listed in DISPATCH_PRIVACY_STORES can read it. " +
			"An unlisted service account receives 401 UNAUTHORIZED. Other callers receive the same 404 as for an unknown project if they cannot see it, and 403 PRIVACY_STORE_REQUIRED if they can.",
		Handler:  (&Server{Server: s}).getProjectPrivacyState,
		Read:     core.ReadNoHistory,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: projectPrivacyState{}, NoETag: "A store needs a current privacy answer, not a cached response."},
		Resource: "privacy-state", Kind: core.KindSingletonForAPI,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
