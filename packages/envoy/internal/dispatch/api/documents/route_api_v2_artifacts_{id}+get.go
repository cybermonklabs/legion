package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:        routing.SightPath,
		Read:         core.ArtifactIncludeRead,
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			core.ArtifactRowText + " " + core.ArtifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: routing.KindItem, Key: "{id}",
		Query:       artifactReadV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.ArtifactV2{}},
		IDs:         core.V2DocumentIDs(),
		Refusals:    core.DocumentRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
