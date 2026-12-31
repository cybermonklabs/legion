package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:        routing.SightPath,
		Read:         core.AnswersAtACut(core.ArtifactIncludeRead, documentAtACut),
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			core.ArtifactRowText + " " + core.ArtifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: routing.KindItem, Key: "{id}",
		Query: artifactReadV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.ArtifactV2{}},
		IDs:   core.V2DocumentIDs(),
		AbsentFields: slices.Concat(asof.DocumentFields(""), []asof.AbsentField{
			{Pointer: "/token", Reason: asof.ReasonNoToken},
		}, asof.BlockFields("/blocks/*")),
		Refusals:    documentAtACutRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
