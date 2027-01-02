package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/artifacts/{id}/asks"),
			conversationkit.AsksAtACutText+"A document made after the cut is 404 ARTIFACT_NOT_FOUND."),
		Description: "List a project document's asks, oldest first, each as GET /api/v2/asks answers it. state=all " +
			"(the default), open, answered or resolved. " + conversationkit.AskRowText + " " + core.IncludedPageLimitText(conversationkit.V2AskList, askroutes.IssueAsksV2Query{}) +
			" an issue's document is 400 ARTIFACT_LINKED, its asks being GET " +
			"/api/v2/issues/{key}/asks, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED; 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listDocumentAsksV2,
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		Query:        askroutes.IssueAsksV2Query{},
		List:         conversationkit.V2AskList,
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		AbsentFields: absent.AskV2Fields("/items/*"),
		Authorities:  []routing.AuthorityRule{conversationkit.AskMarkAuthority},
		IDs:          documentkit.V2DocumentIDs(),
		Refusals:     core.ListRefusals(core.ProjectDocumentRefusals(core.ActingSessionMismatchRefusal)...),
	}
})
