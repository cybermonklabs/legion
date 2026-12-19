package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/specsource"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-sources", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/projects/{key}/spec-sources"),
		Description: "A project's spec sources, the repositories whose approved spec of The Spec it holds, by " +
			"repository, each with the branch it is read from. limit 1 to 200 (default 50) and offset; no item for a " +
			"project that names none. 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.listProjectSpecSourcesV2,
		Resource: "spec-sources", Kind: kindCollection, Key: "{owner}/{repo}",
		Query:    specSourcesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[specsource.SpecSource]{}},
		Refusals: listRefusals(projectMissingRefusal),
	}
})
