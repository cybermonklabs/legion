package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/subscribers"),
		Description: "The sessions subscribed to an issue's topics, and each session with an open unsubscribe request on " +
			"the issue that Envoy still knows, for every authenticated " +
			"caller that sees the issue's project: unsubscribe_requested true only for a session with such a request, " +
			"removable false where only a broader topic matches and no such request is open, and via the first " +
			"broader topic that matches, also beside one of the issue's own. A session the caller may not see is not " +
			"listed. " + core.SessionOrderText +
			"limit 1 to 200 (default 50) and offset; {items, total, limit, offset}. 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ISSUE_NOT_FOUND " +
			"for an issue that does not exist or is of a project the caller does not see.",
		Handler:  (&Server{Server: s}).listIssueSubscribersV2,
		Resource: "subscribers", Kind: routing.KindCollection, Key: "{session_id}",
		Going:       goingapi.Declared{Of: "/issues/{key}/subscribers/{session_id}", After: "after", Noun: "agent session", Label: "title"},
		Query:       issueSubscribersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[conversationkit.Subscriber]{}},
		Refusals:    core.ListRefusals(core.EnvoyListenerRefusals(documentkit.IssueMissingRefusal, core.SessionPositionRefusal)...),
		RefusalForm: routing.RefusalProblem,
	}
})
