package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/access/projects/{key}/repositories", Caller: routing.Caller{Kind: routing.CallerProjectRepositoryReader}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.SecretsBroker}, Pattern: "/projects/{key}/repositories"},
		Sight:    routing.SightOpenOnly,
		Read:     core.ReadNoHistory,
		Description: "The repositories of the project, which the secrets broker holds a GitHub credential's " +
			"repositories to: for each issue of any status, the repository it resolves to (its own, else the " +
			"nearest one above it among its project's issues, else the project's default repository), and the " +
			"repository of each pull request a stored pull request row attributes to it or a link of it names " +
			"(https://github.com/<owner>/<repo>/pull/<n>). The answer is exactly {project, repositories}: the key " +
			"as the path names it, and each repository as owner/name in lower case, once each, sorted byte by " +
			"byte, [] where there is none. One reader reads it, since it names a private project's repositories: " +
			"a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS " +
			"names, so a service account of a listed name in another trusted cluster is not one. When any " +
			"service-account list is set, a service token not listed for this route is 401 UNAUTHORIZED. Other " +
			"authenticated callers receive 403 PROJECT_REPOSITORY_READER_REQUIRED before the handler reads any project. " +
			"A restricted member, which is no listed reader, receives that 403 too, before the sight gate. A request with no credential " +
			"receives 401 NO_IDENTITY. An unknown project returns 404 PROJECT_NOT_FOUND. Project keys match as " +
			fmt.Sprintf("written. An issue whose parent chain is deeper than %d links or loops makes the whole ", core.ParentDepthCap) +
			"answer 500 INTERNAL_ERROR, never a shorter list. This list grants no other route.",
		Handler:  (&Server{Server: s}).getProjectRepositories,
		Resource: "repositories", Kind: routing.KindReport,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: projectRepositories{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, projectRepositoryReaderRefusal, core.ProjectMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
