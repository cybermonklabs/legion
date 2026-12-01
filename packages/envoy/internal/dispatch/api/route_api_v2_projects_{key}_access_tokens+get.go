package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const maxProjectTokenPage = 100

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/access/tokens", Auth: authAny,
		Read:        readNoHistory,
		Description: "List live personal tokens that name this project, newest first. limit 1 to 100 (default 100) and offset; {items, total, limit, offset}. The response omits project keys the caller cannot see. A visible project requires its owner, or the response is 403 PROJECT_OWNER_REQUIRED. A hidden or missing project is 404 PROJECT_NOT_FOUND.",
		Handler:     s.listProjectAgentTokens,
		Resource:    "tokens", Kind: kindCollection, Key: "{id}",
		Query: pageQuery{}, List: listBounds{Default: maxProjectTokenPage, Max: maxProjectTokenPage},
		Shape:       routeShape{Status: http.StatusOK, Response: page[model.ProjectAgentToken]{}},
		OAuthScopes: v2PersonScope,
		Refusals:    listRefusals(projectMissingRefusal, projectOwnerRefusal, databaseUnavailableRefusal),
	}
})
