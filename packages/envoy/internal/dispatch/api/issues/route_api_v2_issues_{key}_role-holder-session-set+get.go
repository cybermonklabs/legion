package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-session-set", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "The session that holds each role of this issue by session, as the Legion daemon last " +
			"published it: " + issueRoleHoldersText + ", two sessions of one role among them, each {role, session, " +
			"claim, works_step, recorded_at}, ordered by role then session. The one-session-per-role fold is at GET " +
			"/api/v2/issues/{key}/role-holder-set and GET /api/v1/issues/{key}/role-holders. A closed issue's read " +
			"too. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).getIssueRoleHolderSessionSet,
		Resource: "role-holder-session-set", Kind: core.KindSingletonForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.IssueRoleHolderSet{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
