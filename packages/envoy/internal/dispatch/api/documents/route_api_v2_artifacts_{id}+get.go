package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{QueryDefaults: map[string]string{"include": "text"}},

		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:        routing.SightPath,
		Read:         core.AnswersAtACut(ArtifactIncludeRead, documentAtACut+" version= reads that version as it stood then, and one made after the cut is 404 VERSION_NOT_FOUND."),
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			ArtifactRowText + " " + ArtifactIncludeText + " " + artifactRetiredText + " " +
			"version=<number> reads one version: selected_version holds what Dispatch recorded of it (its number, whether it is a named one, its summary, authors, time, size, type and hash, " +
			"and a file's token), include=text the Markdown that it stores, with no token, asks and delete_count, which belong to the live document, and include=blocks the blocks of that version, " +
			"with ranges into the Markdown as this build renders it, which include=text,blocks answers. A version that stores a file or an image has neither. A number that names no version of it is 404 VERSION_NOT_FOUND. " +
			"include=task_identities, beside include=blocks and version=, adds block_id to plan_task blocks only: the graph address plus @ and " +
			"the first version of the task's uninterrupted run up to that version. " +
			"404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactV2,
		Resource: "artifacts", Kind: routing.KindItem, Key: "{id}",
		Query: artifactReadV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: ArtifactReadV2{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: OutsideSchemaText{}}},
		},
		IDs: documentkit.V2DocumentIDs(),
		AbsentFields: slices.Concat(asof.DocumentFields(""), []asof.AbsentField{
			{Pointer: "/token", Reason: asof.ReasonNoToken},
		}, asof.BlockFields("/blocks/*")),
		Refusals: documentAtACutRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal,
			documentkit.VersionMissingRefusal, core.ValueInvalidRefusal),
	}
})
