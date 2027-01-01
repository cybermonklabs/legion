package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Going:        goingapi.Declared{QueryDefaults: map[string]string{"include": "text"}},
		Sight:        core.SightPathForAPI,
		Read:         core.AnswersAtACut(ArtifactIncludeRead, documentAtACut),
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			ArtifactRowText + " " + ArtifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Query: artifactReadV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactV2{}},
		IDs:   documentkit.V2DocumentIDs(),
		AbsentFields: slices.Concat(asof.DocumentFields(""), []asof.AbsentField{
			{Pointer: "/token", Reason: asof.ReasonNoToken},
		}, asof.BlockFields("/blocks/*")),
		Refusals:    documentAtACutRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
