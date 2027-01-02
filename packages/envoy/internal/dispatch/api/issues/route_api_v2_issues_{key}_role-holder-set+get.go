package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-set", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Read: s.DeclaredRead("GET /api/v1/issues/{key}/role-holders"),
		Description: "The fold of the set the Legion daemon last published, one session per role: " +
			issuekit.SeenIssueRoleHoldersText + ", and " + issueRoleHolderRevisionText + ". A closed issue's read too. 404 ISSUE_NOT_FOUND for an issue that does " +
			"not exist.",
		Handler:  (&Server{Server: s}).getIssueRoleHolders,
		Resource: "role-holder-set", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: issueRoleHolders{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
	}
})
