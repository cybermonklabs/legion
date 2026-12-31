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
			"open, answered or resolved. artifact=<document id>, the full lower-case id of a document, keeps the asks about that document: those of its " +
			"blocks, those anchored in it, and the sources of the asks copied into it. An artifact in any other form is 400 INVALID_QUERY; the id of a " +
			"document that the issue does not hold keeps no ask. include_issue_open=true adds the issue's other open asks to those of the artifact, " +
			"each ask once, and state filters them all; without an artifact it is 400 INVALID_QUERY. " + core.AskRowText + " " + core.IncludedPageLimitText(core.V2AskList, askroutes.AsksOfIssueV2Query{}) +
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
