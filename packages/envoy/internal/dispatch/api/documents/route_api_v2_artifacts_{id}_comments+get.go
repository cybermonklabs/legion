package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/comments"),
		Description: "List a project document's comments, every comment and reply, oldest first, each as the issue " +
			"comment list answers it. limit 1 to 200 (default 50) and offset. The answer " +
			"carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event " +
			"included, and for every page; If-None-Match answers 304. An issue's document is 400 ARTIFACT_LINKED, its " +
			"comments being its issue's, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED; 404 " +
			"ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listArtifactCommentsV2,
		Resource: "comments", Kind: routing.KindCollection, Key: "{id}",
		Going:       goingapi.Declared{Of: "/comments/{id}", Noun: "comment", Label: "body", Content: []string{"body", "suggestion"}},
		Query:       artifactCommentsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.ShapedComment]{}},
		IDs:         documentkit.V2DocumentIDs(),
		Refusals:    core.ListRefusals(core.ProjectDocumentRefusals()...),
		RefusalForm: routing.RefusalProblem,
	}
})
