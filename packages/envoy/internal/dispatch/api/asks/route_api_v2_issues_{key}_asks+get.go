package asks

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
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
			"An issue made after the cut is 404 ISSUE_NOT_FOUND. artifact= is 400 "+contracts.DispatchAsOfNotServed+" at a cut: the list without it holds every ask of the issue, "+
			"each naming its document in block_artifact.id, else in anchor.artifact_id."),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. artifact=<document id>, the full lower-case id of a document, keeps the asks about that document: those of its " +
			"blocks, those anchored in it, and the sources of the asks copied into it. An artifact in any other form is 400 INVALID_QUERY; the id of a " +
			"document that the issue does not hold keeps no ask. include_issue_open=true adds the issue's other open asks to those of the artifact, " +
			"each ask once, and state filters them all; without an artifact it is 400 INVALID_QUERY. " + conversationkit.AskRowText + " " + core.IncludedPageLimitText(conversationkit.V2AskList, askroutes.AsksOfIssueV2Query{}) +
			" {items, total, limit, offset}. Dispatch-As-Of gives the time of the answer, and as_of= with the time of the first page " +
			"reads the other pages as the list stood then. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueAsksV2,
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:        askroutes.AsksOfIssueV2Query{},
		List:         conversationkit.V2AskList,
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		AbsentFields: askroutes.LeftOutV2("/items/*"),
		Authorities:  []core.AuthorityRuleForAPI{conversationkit.AskMarkAuthority},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal, core.ActingSessionMismatchRefusal, core.FormNotServedAtACutRefusal,
			apicode.Refusal{Condition: apicode.IssueAsksArtifactInvalid, Code: apicode.InvalidQuery}),
	}
})
