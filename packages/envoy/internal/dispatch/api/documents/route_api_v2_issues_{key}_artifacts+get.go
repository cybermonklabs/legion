package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:        core.SightPathForAPI,
		Read:         ArtifactIncludeRead,
		Judge:        &core.JudgeAdmission{Queries: []string{"include=text&slug=spec"}},
		VariesOnAsks: true,
		Description: "List an issue's documents, files and images, its spec among them, oldest first. " + ArtifactRowText +
			" " + artifactSlugText + " " + ArtifactIncludeText + " A deleted document is left out; include_deleted=true " +
			"lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever include= asks, and a " +
			"value other than true or false is 400 INVALID_QUERY. " + core.IncludedPageLimitText(V2ArtifactList, artifactListV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueArtifactsV2,
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:         artifactListV2Query{},
		List:          V2ArtifactList,
		Shape:         core.RouteShape{Status: http.StatusOK, Response: core.Page[documentkit.ArtifactV2]{}},
		DocumentOwner: core.DocumentOwnerIssueForAPI,
		Refusals:      core.DocumentRefusals(core.ListRefusals(documentkit.IssueMissingRefusal)...),
		RefusalForm:   core.RefusalProblem,
	}
})
