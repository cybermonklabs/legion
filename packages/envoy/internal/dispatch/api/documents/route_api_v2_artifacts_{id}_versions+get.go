package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/versions", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, SightInSnapshot: true,
		Read: core.AnswersAtACut(core.ReadNoHistory, "At a cut the route lists the versions made by then, and total counts them. "+core.AsOfRemovedDocumentAtACut),
		Description: "List an artifact's versions: " +
			"no markdown; token is a file's or a picture's version token, which an upload replacing " +
			"that version names as its precondition, and a document's version carries none. sort=number (the default, " +
			"oldest first) or -number. limit 1 to 200 (default 50) and offset. GET " +
			"/api/v2/artifacts/{id}/versions/{number} reads one. 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listArtifactVersionsV2,
		Resource: "versions", Kind: routing.KindCollection, Key: "{number}",
		Query:        artifactVersionsV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[model.Version]{}},
		IDs:          documentkit.V2DocumentIDs(),
		AbsentFields: []asof.AbsentField{},
		Refusals:     core.ListRefusals(core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm:  routing.RefusalProblem,
	}
})
