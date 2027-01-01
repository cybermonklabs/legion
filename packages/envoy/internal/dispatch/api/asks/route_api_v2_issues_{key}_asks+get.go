package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/asks"),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. " + conversationkit.AskRowText + " " + core.IncludedPageLimitText(conversationkit.V2AskList, askroutes.IssueAsksV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueAsksV2,
		Going:    goingapi.Declared{Label: "question", Of: "/asks/{id}", Noun: "ask"},
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       askroutes.IssueAsksV2Query{},
		List:        conversationkit.V2AskList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		Authorities: []core.AuthorityRuleForAPI{conversationkit.AskMarkAuthority},
		Refusals:    core.ListRefusals(documentkit.IssueMissingRefusal, core.ActingSessionMismatchRefusal),
	}
})
