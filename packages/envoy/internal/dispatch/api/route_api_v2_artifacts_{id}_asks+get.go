package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/asks"),
		Description: "List a project document's asks, oldest first, each as GET /api/v2/asks answers it. state=all " +
			"(the default), open, answered or resolved. " + core.AskRowText + " " + core.IncludedPageLimitText(core.V2AskList, artifactAsksV2Query{}) +
			" an issue's document is 400 ARTIFACT_LINKED, its asks being GET " +
			"/api/v2/issues/{key}/asks, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED; 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&server{Server: s}).listArtifactAsksV2,
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		Query:       artifactAsksV2Query{},
		List:        core.V2AskList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.AskV2]{}},
		Authorities: []routing.AuthorityRule{core.AskMarkAuthority},
		IDs:         v2DocumentIDs(),
		Refusals:    core.ListRefusals(projectDocumentRefusals(core.ActingSessionMismatchRefusal)...),
	}
})
