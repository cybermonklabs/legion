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
		// Reads the project's row, what its issues resolve to (issue_resolved once its fill is done,
		// else the parent chains) and their pull requests in one read-only snapshot, for the listed
		// service accounts alone.
		Read: readNoHistory,
		Description: "The repositories of the project, which the secrets broker holds a GitHub credential's " +
			"repositories to: for each issue of any status, the repository it resolves to (its own, else the " +
			"nearest one above it among its project's issues, else the project's default repository), and the " +
			"repository of each pull request a stored pull request row attributes to it or a link of it names " +
			"(https://github.com/<owner>/<repo>/pull/<n>). The answer is exactly {project, repositories}: the key " +
			"as the path names it, and each repository as owner/name in lower case, once each, sorted byte by " +
			"byte, [] where there is none. One reader reads it, since it names a private project's repositories: " +
			"a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS " +
			"names, so a service account of a listed name in another trusted cluster is not one. While the " +
			"setting or DISPATCH_ACCESS_ACCOUNTS lists any entry, a service-account token that no entry of the " +
			"setting names is 401 UNAUTHORIZED here, the answer of a bearer Dispatch does not know, as it is on " +
			"every route but the secrets broker's access answers, which accept an entry DISPATCH_ACCESS_ACCOUNTS " +
			"lists. Every other caller with a credential (a person's sign-in, a personal token, the shared agent " +
			"token, any broker token, a broker token whose service the setting lists among them, and every " +
			"service-account token while neither setting lists any entry) is 403 PROJECT_REPOSITORY_READER_REQUIRED " +
			"before anything is read, naming no project, and a " +
			"restricted member's is 403 RESTRICTED_MEMBER from the gate, as on every route its class holds; a " +
			"request with no credential, or one whose credential does not verify, is answered as every route " +
			"answers it (401 NO_IDENTITY for none). 404 PROJECT_NOT_FOUND for a key no project has, matched as " +
			fmt.Sprintf("written. An issue whose parent chain is deeper than %d links or loops makes the whole ", parentDepthCap) +
			"answer 500 INTERNAL_ERROR, never a shorter list. A listed entry's token reads this route alone, and " +
			"the access answers if DISPATCH_ACCESS_ACCOUNTS lists it too: every other route of the API, public ones " +
			"and the test hooks included, and the live socket answer it " +
			"401 UNAUTHORIZED before anything is read; the paths that read no credential (/healthz, /livez, " +
			"/metrics, /auth/*, the dashboard's files) answer it as they answer any request.",
		Handler:  s.getProjectRepositories,
		Resource: "repositories", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: projectRepositories{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectRepositoryReaderRefusal, projectMissingRefusal},
	}
})
