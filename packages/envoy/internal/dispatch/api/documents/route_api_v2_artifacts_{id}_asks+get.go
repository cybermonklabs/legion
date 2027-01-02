package documents

import (
	"github.com/sjawhar/envoy/internal/contracts"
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
		Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/artifacts/{id}/asks"), "At a cut the route lists the document's asks that existed then, each at its "+
			"newest state event at or before the cut, with its newest reply then; state keeps those in the state then, and total counts them. "+
			"include=thread gives each thread as it stood at the cut. At a cut include=mark is 400 "+contracts.DispatchAsOfNotServed+"."),
		Description: "List a project document's asks, oldest first, each as GET /api/v2/asks answers it. state=all " +
			"(the default), open, answered or resolved. " + conversationkit.AskRowText + " " + core.IncludedPageLimitText(conversationkit.V2AskList, askroutes.IssueAsksV2Query{}) +
			" an issue's document is 400 ARTIFACT_LINKED, its asks being GET " +
			"/api/v2/issues/{key}/asks, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED; 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listDocumentAsksV2,
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		Query:        askroutes.IssueAsksV2Query{},
		List:         conversationkit.V2AskList,
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		AbsentFields: askroutes.UnmarkedLeftOutV2("/items/*"),
		Authorities:  []routing.AuthorityRule{conversationkit.AskMarkAuthority},
		IDs:          documentkit.V2DocumentIDs(),
		Refusals:     core.ListRefusals(core.ProjectDocumentRefusals(core.ActingSessionMismatchRefusal, core.FormNotServedAtACutRefusal)...),
	}
})
