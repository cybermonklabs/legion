package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-set", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/role-holders"),
		Description: "The fold of the set the Legion daemon last published, one session per role: " +
			issueRoleHoldersText + ", and " + issueRoleHolderRevisionText + ". A closed issue's read too. 404 ISSUE_NOT_FOUND for an issue that does " +
			"not exist.",
		Handler:  (&Server{Server: s}).getIssueRoleHolders,
		Resource: "role-holder-set", Kind: core.KindSingletonForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: issueRoleHolders{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
