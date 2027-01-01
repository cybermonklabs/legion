package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-session-set", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "The session that holds each role of this issue by session, as the Legion daemon last " +
			"published it: " + issueRoleHoldersText + ", two sessions of one role among them, each {role, session, " +
			"claim, works_step, recorded_at}, ordered by role then session. The one-session-per-role fold is at GET " +
			"/api/v2/issues/{key}/role-holder-set and GET /api/v1/issues/{key}/role-holders. A closed issue's read " +
			"too. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).getIssueRoleHolderSessionSet,
		Resource: "role-holder-session-set", Kind: routing.KindSingleton,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: legionkit.IssueRoleHolderSet{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
