package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:        core.SightPathForAPI,
		Read:         ArtifactIncludeRead,
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			ArtifactRowText + " " + ArtifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Query:       artifactReadV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactV2{}},
		IDs:         documentkit.V2DocumentIDs(),
		Refusals:    core.DocumentRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
