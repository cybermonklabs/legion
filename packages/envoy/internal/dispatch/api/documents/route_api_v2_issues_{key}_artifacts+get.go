package documents

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(ArtifactIncludeRead, "At a cut the route lists the documents, files and images that the issue held then, and slug= those at that slug or of that file name then. "+
			documentListAtACut+" An issue made after the cut is 404 ISSUE_NOT_FOUND."),
		Judge:        &routing.JudgeAdmission{Queries: []url.Values{{"slug": {"spec"}, "include": {"text"}}}},
		VariesOnAsks: true,
		Description: "List an issue's documents, files and images, its spec among them, oldest first. " + ArtifactRowText +
			" " + artifactSlugText + " " + issueArtifactSlugsText + " " + ArtifactIncludeText + " A deleted document is left out; include_deleted=true " +
			"lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever include= asks, and a " +
			"value other than true or false is 400 INVALID_QUERY. " + core.IncludedPageLimitText(V2ArtifactList, artifactListV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueArtifactsV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query: artifactListV2Query{},
		List:  V2ArtifactList,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.Page[documentkit.ArtifactV2]{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: OutsideSchemaText{}}},
		},
		DocumentOwner: routing.DocumentOwnerIssue,
		AbsentFields:  slices.Concat(asof.DocumentFields("/items/*"), asof.BlockFields("/items/*/blocks/*")),
		Refusals:      documentAtACutRefusals(core.ListRefusals(documentkit.IssueMissingRefusal, core.FormNotServedAtACutRefusal, core.ValuePastBoundRefusal)...),
	}
})

const issueArtifactSlugsMax = contracts.ReferenceTargetsMax

var issueArtifactSlugsText = "slug= may be given up to " + strconv.Itoa(issueArtifactSlugsMax) + " times, and the list " +
	"keeps each artifact that any of them names, once; more are 400 CAP_EXCEEDED."

func keepNamedByAny(list *ArtifactList, slugs []string) error {
	if len(slugs) > issueArtifactSlugsMax {
		return apiform.CountExceeded(apicode.CapExceeded, "slug", len(slugs), issueArtifactSlugsMax)
	}
	slugs = slices.DeleteFunc(slices.Clone(slugs), func(slug string) bool { return slug == "" })
	if len(slugs) == 0 {
		list.Standing()
		return nil
	}
	named := "any(" + list.Argument(slugs) + ")"
	list.Where("(slug = " + named + " or (kind = 'doc' and name = " + named + " and " + core.StandingArtifact + "))")
	return nil
}
