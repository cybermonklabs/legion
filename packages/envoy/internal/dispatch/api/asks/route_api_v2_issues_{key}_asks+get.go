package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/issues/{key}/asks"), "At a cut the route lists the asks that existed then, each at its newest "+
			"state event at or before the cut, with its newest reply then; state keeps those in the state then, and total counts them. "+
			"include=thread gives each thread as it stood at the cut. An issue made after the cut is 404 ISSUE_NOT_FOUND."),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. " + conversationkit.AskRowText + " " + core.IncludedPageLimitText(conversationkit.V2AskList, askroutes.IssueAsksV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueAsksV2,
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		Query:        askroutes.IssueAsksV2Query{},
		List:         conversationkit.V2AskList,
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		AbsentFields: askroutes.LeftOutV2("/items/*"),
		Authorities:  []routing.AuthorityRule{conversationkit.AskMarkAuthority},
		Refusals:     core.ListRefusals(documentkit.IssueMissingRefusal, core.ActingSessionMismatchRefusal),
	}
})
