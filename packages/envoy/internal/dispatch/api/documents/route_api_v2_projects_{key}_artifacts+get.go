package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(ArtifactIncludeRead, "At a cut the route lists the documents, files and images that the project held then, its own and its issues' but the issues' specs, "+
			"issue=none its own, and slug= those at that slug or of that file name then. "+documentListAtACut+
			" issue=<key> and reference= are 400 AS_OF_NOT_SERVED too. A project made after the cut is 404 PROJECT_NOT_FOUND."),
		VariesOnAsks: true,
		Description: "List a project's documents, files and images, oldest first: its own and its issues' " +
			"but the issues' specs. issue=none keeps the project's own, which no issue holds, and issue=<key> one issue's. " +
			ArtifactRowText + " A retired document is left out unless slug= names its exact slug. " +
			"slug=<slug or file name> keeps the artifacts at that slug and the standing documents of that " +
			"exact file name, of the owners the list holds: " +
			"one row for an owner that holds one, or more where one document's file name is another's slug " +
			"or standing documents share a file name. reference=<text> keeps standing artifacts of any kind whose id, slug or " +
			"file name equals the text, in the same order. With issue=none, those are the project's own alone. A retired artifact is always left out of a " +
			"reference= result. " + ArtifactIncludeText + " A deleted document is left out; " +
			"include_deleted=true lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever " +
			"include= asks, beside issue= or without it, and a value other than true or false is 400 INVALID_QUERY. " +
			core.IncludedPageLimitText(artifactListBounds, projectArtifactsV2Query{}) +
			" limit=0 answers the count alone. {items, total, limit, offset, next}. " + core.NextPageOrOffsetText + " 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).listProjectArtifactsV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query:  projectArtifactsV2Query{},
		List:   artifactListBounds,
		Orders: []keyset.Order{core.ByCreation},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.NextPage[documentkit.ArtifactV2]{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: OutsideSchemaText{}}},
		},
		DocumentOwner: routing.DocumentOwnerProject,
		AbsentFields:  slices.Concat(asof.DocumentFields("/items/*"), asof.BlockFields("/items/*/blocks/*")),
		Refusals:      documentAtACutRefusals(core.NextPageOrOffsetRefusals(core.ProjectMissingRefusal, core.FormNotServedAtACutRefusal)...),
		RefusalForm:   routing.RefusalProblem,
	}
})
