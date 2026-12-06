package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/privacy", Auth: authAny,
		Description: "Read the project's current privacy generation, all current closing and return confirmations, and, while closing or private, its admitted repositories and open repository joins. Declared projected-token confirmer subjects may read every project; a DISPATCH_PRIVACY_READERS subject reads its own project alone, in every state, and another key is 404 PROJECT_NOT_FOUND before any project is read; other credentials read only projects their row-security viewer can see. An invisible or absent project is 404 PROJECT_NOT_FOUND. No confirmation is filtered for an admitted reader. Public projects omit admitted_repositories and repository_joins.",
		Handler:     s.getProjectPrivacy, Read: readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectPrivacy{}},
		Resource: "privacy", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
