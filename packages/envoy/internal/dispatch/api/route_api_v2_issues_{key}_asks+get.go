package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/asks"),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. artifact=<document id>, the full id of a document of the issue, keeps the asks about it: those of its blocks, " +
			"those anchored in it, and the sources of the asks copied into it. include_issue_open=true, which takes an artifact, adds the issue's " +
			"other open asks, each ask once; state then filters them all. A document that the issue does not hold keeps no ask. An artifact that is no such id, " +
			"or include_issue_open=true with no artifact, is 400 INVALID_QUERY. " + core.AskRowText + " " + core.IncludedPageLimitText(core.V2AskList, askroutes.AsksOfIssueV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&server{Server: s}).listIssueAsksV2,
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       askroutes.AsksOfIssueV2Query{},
		List:        core.V2AskList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		Authorities: []core.AuthorityRuleForAPI{core.AskMarkAuthority},
		Refusals: core.ListRefusals(core.IssueMissingRefusal, core.ActingSessionMismatchRefusal,
			apicode.Refusal{Condition: apicode.IssueAsksArtifactInvalid, Code: apicode.InvalidQuery}),
		RefusalForm: core.RefusalProblem,
	}
})
