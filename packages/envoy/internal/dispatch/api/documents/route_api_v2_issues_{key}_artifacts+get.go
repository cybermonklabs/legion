package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:        routing.SightPath,
		Read:         core.ArtifactIncludeRead,
		VariesOnAsks: true,
		Description: "List an issue's documents, files and images, its spec among them, oldest first. " + core.ArtifactRowText +
			" " + artifactSlugText + " " + core.ArtifactIncludeText + " A deleted document is left out; include_deleted=true " +
			"lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever include= asks, and a " +
			"value other than true or false is 400 INVALID_QUERY. " + core.IncludedPageLimitText(core.V2ArtifactList, artifactListV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueArtifactsV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query:         artifactListV2Query{},
		List:          core.V2ArtifactList,
		Shape:         core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ArtifactV2]{}},
		DocumentOwner: routing.DocumentOwnerIssue,
		Refusals:      core.DocumentRefusals(core.ListRefusals(core.IssueMissingRefusal)...),
		RefusalForm:   routing.RefusalProblem,
	}
})
