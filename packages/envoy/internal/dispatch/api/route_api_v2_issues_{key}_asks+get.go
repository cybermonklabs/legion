package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/issues/{key}/asks"), "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, "+
			"with its newest reply then; state keeps those in the state then, and total counts them. include=thread gives each thread as it stood at the cut. "+
			"An issue made after the cut is 404 ISSUE_NOT_FOUND."),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. " + core.AskRowText + " " + core.IncludedPageLimitText(core.V2AskList, askroutes.AsksOfIssueV2Query{}) +
			" {items, total, limit, offset}. Dispatch-As-Of gives the time of the answer, and as_of= with the time of the first page " +
			"reads the other pages as the list stood then. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&server{Server: s}).listIssueAsksV2,
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:        askroutes.AsksOfIssueV2Query{},
		List:         core.V2AskList,
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		AbsentFields: askroutes.LeftOutV2("/items/*"),
		Authorities:  []core.AuthorityRuleForAPI{core.AskMarkAuthority},
		Refusals:     core.ListRefusals(core.IssueMissingRefusal, core.ActingSessionMismatchRefusal),
		RefusalForm:  core.RefusalProblem,
	}
})
