package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Caller: routing.Caller{Kind: routing.CallerPrivacyStore}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.SessionDatabaseGuard}, Pattern: "/projects/{key}/privacy"},
		Sight:    routing.SightPath, FullMembersOnly: true, PrivacyStoresReach: true,
		Description: "Read the project's current privacy state and revision from the database. " +
			"Only a verified service account listed in DISPATCH_PRIVACY_STORES can read it. " +
			"An unlisted service account receives 401 UNAUTHORIZED. Other callers receive the same 404 as for an unknown project if they cannot see it, and 403 PRIVACY_STORE_REQUIRED if they can.",
		Handler:  (&Server{Server: s}).getProjectPrivacyState,
		Read:     core.ReadNoHistory,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: projectPrivacyState{}, NoETag: "A store needs a current privacy answer, not a cached response."},
		Resource: "privacy-state", Kind: routing.KindSingleton,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
