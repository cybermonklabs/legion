package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: projectRepositoriesPattern, Auth: authAny, Versions: onlyV2,
		// A listed reader's alone, as the access answers are an access account's: every person is
		// refused before anything is read, so the gate holds it as the other service callers' rows.
		Sight: sightOpenOnly,
		// Reads the project's row, the parent chains of its issues and their pull requests in one
		// read-only snapshot, for the listed service accounts alone.
		Read: readNoHistory,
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
			"A restricted member receives 403 RESTRICTED_MEMBER from the sight gate. A request with no credential " +
			"receives 401 NO_IDENTITY. An unknown project returns 404 PROJECT_NOT_FOUND. Project keys match as " +
			fmt.Sprintf("written. An issue whose parent chain is deeper than %d links or loops makes the whole ", parentDepthCap) +
			"answer 500 INTERNAL_ERROR, never a shorter list. This list grants no other route.",
		Handler:  s.getProjectRepositories,
		Resource: "repositories", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: projectRepositories{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectRepositoryReaderRefusal, projectMissingRefusal},
	}
})
