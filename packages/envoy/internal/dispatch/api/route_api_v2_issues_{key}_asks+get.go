package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/asks"),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. " + core.AskRowText + " " + core.IncludedPageLimitText(core.V2AskList, core.IssueAsksV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&server{Server: s}).listIssueAsksV2,
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		Query:       core.IssueAsksV2Query{},
		List:        core.V2AskList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.AskV2]{}},
		Authorities: []routing.AuthorityRule{core.AskMarkAuthority},
		Refusals:    core.ListRefusals(core.IssueMissingRefusal, core.ActingSessionMismatchRefusal),
	}
})
