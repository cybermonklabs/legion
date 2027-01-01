package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/events/pages", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "Read independent event pages for the repeated issue parameter, 1 to 50 distinct issue keys, " +
			"in the request's order. issue_before=<key>:<seq>, repeatable once per requested issue, keeps that issue's " +
			"events below the exclusive seq cursor; no cursor reads its newest events. events_limit is one integer " +
			"from 1 to 200 (default 200), applied to each issue. Each page equals GET /api/v2/issues/{key}/events " +
			"with sort=-seq, the same before and limit, projected to only seq, type, created_at and actor, in descending " +
			"seq order, a row of type event.withheld among them. actor is rendered as on that route, including its proven mark. {pages, events_limit}, each " +
			"page {issue_key, events, error}; error is null on success, and an absent issue, or one of a project hidden from the caller, gets empty events and " +
			"{code: ISSUE_NOT_FOUND, error: no issue <key>} without changing its peers. A page shorter than " +
			"events_limit is its issue's last page. Payloads, trees and totals are not returned. No issues, " +
			"more than 50, a repeated or empty key, an invalid events_limit, or a cursor naming an unrequested issue " +
			"or naming one twice is 400 INVALID_QUERY before any event read. A malformed issue_before or a seq " +
			"outside 0 to 2147483647 is 400 POSITION_INVALID before any event read. Like the per-issue v2 route, " +
			"this read admits read-only tokens without a cut, refuses as_of as 400 QUERY_KEY_UNKNOWN and refuses " +
			"a token carrying a cut as 403 AS_OF_TOKEN_NOT_SERVED.",
		Handler:  (&Server{Server: s}).listEventPagesV2,
		Resource: "pages", Kind: routing.KindReport,
		Query: eventPagesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: eventPagesV2{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.PositionRefusal,
			{Condition: apicode.EventPagesIssuesInvalid, Code: apicode.InvalidQuery},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
