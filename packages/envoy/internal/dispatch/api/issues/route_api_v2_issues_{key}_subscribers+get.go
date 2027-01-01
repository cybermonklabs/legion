package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/subscribers"),
		Description: "The sessions subscribed to an issue's topics, and each session with an open unsubscribe request on " +
			"the issue that Envoy still knows, for every authenticated " +
			"caller that sees the issue's project: unsubscribe_requested true only for a session with such a request, " +
			"removable false where only a broader topic matches and no such request is open, and via the first " +
			"broader topic that matches, also beside one of the issue's own. A session the caller may not see has " +
			"no title and no state, is not live, and has as last_seen the time of its newest such request, else 0. " + core.SessionOrderText +
			"limit 1 to 200 (default 50) and offset; {items, total, limit, offset}. 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ISSUE_NOT_FOUND " +
			"for an issue that does not exist or is of a project the caller does not see.",
		Handler:  (&Server{Server: s}).listIssueSubscribersV2,
		Resource: "subscribers", Kind: core.KindCollectionForAPI, Key: "{session_id}",
		Query:       issueSubscribersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[conversationkit.Subscriber]{}},
		Refusals:    core.ListRefusals(core.EnvoyListenerRefusals(documentkit.IssueMissingRefusal, core.SessionPositionRefusal)...),
		RefusalForm: core.RefusalProblem,
	}
})
