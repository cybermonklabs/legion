package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:        core.SightPathForAPI,
		Read:         core.AnswersAtACut(core.ArtifactIncludeRead, core.AsOfDocumentV2AtACut),
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			core.ArtifactRowText + " " + core.ArtifactIncludeText + " " + core.DocumentRetiredText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Query: artifactReadV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.ArtifactV2{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.OutsideSchemaText{}}},
		},
		IDs: core.V2DocumentIDs(),
		AbsentFields: slices.Concat(asof.DocumentFields(""), []asof.AbsentField{
			{Pointer: "/token", Reason: asof.ReasonNoToken},
		}, asof.BlockFields("/blocks/*")),
		Refusals:    core.DocumentAtACutRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
