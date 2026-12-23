package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/force-start-grants", Auth: authAny, Versions: onlyV2,
		Sight: sightDeployment,
		Description: "List every stored explicit Force start grant. Any authenticated credential may read, including read-only credentials " +
			"and credentials without force-start. A read-only token that carries a cut is 403 AS_OF_TOKEN_NOT_SERVED and reads nothing: " +
			"the inventory holds no past answer. Each entry carries only holder, granted_by and granted_at. " +
			"holder is a person, or a token identified by owner and id. No token secret or hash is returned. " +
			"The usual collection limit and offset bounds apply, and every stored row can be enumerated through the pages. " +
			"This reads explicit_scope_grants and neither creates nor changes a grant. Other methods, query parameters and request bodies grant nothing.",
		Handler:  s.getForceStartGrants,
		Resource: "force-start-grants", Kind: kindCollection,
		Read:               readNoHistory,
		AllCredentialsRead: true,
		Query:              pageQuery{},
		Shape:              routeShape{Status: http.StatusOK, Response: page[model.ForceStartGrant]{}},
		Refusals:           listRefusals(),
	}
})
