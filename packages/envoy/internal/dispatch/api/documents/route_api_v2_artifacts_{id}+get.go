package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:        core.SightPathForAPI,
		Read:         core.ArtifactIncludeRead,
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			core.ArtifactRowText + " " + core.ArtifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Query:       artifactReadV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.ArtifactV2{}},
		IDs:         core.V2DocumentIDs(),
		Refusals:    core.DocumentRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
