package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read: core.AnswersAtACut(core.ArtifactIncludeRead, "At a cut the route lists the documents, files and images that the issue held then, and slug= those at that slug or of that file name then. "+
			documentListAtACut+" An issue made after the cut is 404 ISSUE_NOT_FOUND."),
		Judge:        &core.JudgeAdmission{Queries: []string{"include=text&slug=spec"}},
		VariesOnAsks: true,
		Description: "List an issue's documents, files and images, its spec among them, oldest first. " + core.ArtifactRowText +
			" " + artifactSlugText + " " + core.ArtifactIncludeText + " A deleted document is left out; include_deleted=true " +
			"lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever include= asks, and a " +
			"value other than true or false is 400 INVALID_QUERY. " + core.IncludedPageLimitText(core.V2ArtifactList, artifactListV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueArtifactsV2,
		Going:    goingapi.Declared{Of: "/artifacts/{id}", Noun: "document", Label: "name"},
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:         artifactListV2Query{},
		List:          core.V2ArtifactList,
		Shape:         core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ArtifactV2]{}},
		DocumentOwner: core.DocumentOwnerIssueForAPI,
		AbsentFields:  slices.Concat(asof.DocumentFields("/items/*"), asof.BlockFields("/items/*/blocks/*")),
		Refusals:      documentAtACutRefusals(core.ListRefusals(core.IssueMissingRefusal, core.FormNotServedAtACutRefusal)...),
		RefusalForm:   core.RefusalProblem,
	}
})
