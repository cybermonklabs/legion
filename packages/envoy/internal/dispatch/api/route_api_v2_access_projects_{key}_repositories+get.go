package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: projectRepositoriesPattern, Auth: authAny,
		// Reads the project's row and the parent chains of its issues in one read-only snapshot,
		// for the listed service accounts alone.
		Read: readNoHistory,
		Description: "The repositories every issue of the project resolves to, which the secrets broker holds a " +
			"GitHub credential's repositories to: for each issue of any status, its own repository, else the " +
			"nearest one above it among its project's issues, else the project's default repository. The answer " +
			"is exactly {project, repositories}: the key as the path names it, and each repository as owner/name " +
			"in lower case, once each, sorted byte by byte, [] where no issue resolves to one. One reader reads " +
			"it, since it names a private project's repositories: a verified service-account token whose subject " +
			"DISPATCH_PROJECT_REPOSITORY_READERS lists. Every other caller with a credential (a person's sign-in, " +
			"a personal token, the shared agent token, any broker token, a broker token whose service the setting " +
			"lists among them, or a service-account token whose subject it does not list) is 403 " +
			"PROJECT_REPOSITORY_READER_REQUIRED before anything is read, naming no project, and so is every " +
			"caller while the setting is unset; a request with no credential, or one whose credential does not " +
			"verify, is answered as every route answers it (401 NO_IDENTITY for none). 404 PROJECT_NOT_FOUND " +
			fmt.Sprintf("for a key no project has, matched as written. An issue whose parent chain is deeper than %d ", parentDepthCap) +
			"links or loops makes the whole answer 500 INTERNAL_ERROR, never a shorter list. A listed subject's " +
			"token reads this route alone: every other route, public ones included, answers it 401 UNAUTHORIZED " +
			"before anything is read, as a bearer Dispatch does not know.",
		Handler:  s.getProjectRepositories,
		Resource: "repositories", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: projectRepositories{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectRepositoryReaderRefusal, projectMissingRefusal},
	}
})
