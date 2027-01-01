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
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "The repositories of the project, which the secrets broker holds a GitHub credential's " +
			"repositories to: for each issue of any status, the repository it resolves to (its own, else the " +
			"nearest one above it among its project's issues, else the project's default repository), and the " +
			"repository of each pull request a stored pull request row attributes to it or a link of it names " +
			"(https://github.com/<owner>/<repo>/pull/<n>). The answer is exactly {project, repositories}: the key " +
			"as the path names it, and each repository as owner/name in lower case, once each, sorted byte by " +
			"byte, [] where there is none. One reader reads it, since it names a private project's repositories: " +
			"a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS " +
			"names, so a service account of a listed name in another trusted cluster is not one. Any other " +
			"authenticated caller, including a verified service-account token that is not listed, gets " +
			"403 PROJECT_REPOSITORY_READER_REQUIRED before anything is read, naming no project. A request " +
			"with no credential, or one whose credential does not verify, is answered as every route " +
			"answers it (401 NO_IDENTITY for none). 404 PROJECT_NOT_FOUND for a key no project has, matched as " +
			fmt.Sprintf("written. An issue whose parent chain is deeper than %d links or loops makes the whole ", core.ParentDepthCap) +
			"answer 500 INTERNAL_ERROR, never a shorter list. This list grants no other route.",
		Handler:  (&Server{Server: s}).getProjectRepositories,
		Resource: "repositories", Kind: routing.KindReport,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: projectRepositories{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, projectRepositoryReaderRefusal, core.ProjectMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
