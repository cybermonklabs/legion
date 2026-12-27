package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/deploys", Auth: authAny, Versions: onlyV2,
<<<<<<< 05a4f6ee
		Sight:      sightOpenOnly,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Read:       declaredRead("GET /api/v1/deploys"),
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		Read: declaredRead("GET /api/v1/deploys"),
=======
		Sight: sightUntilPrivate,
		Read:  declaredRead("GET /api/v1/deploys"),
>>>>>>> origin/legion/i19-e812
		Description: "The programs' current deploys in the repository repo= names (owner/repo; any other value, " +
			"none among them, is 400 DEPLOY_INPUT), ordered by program, each with its source, its writer, its " +
			"workflow run attempt, known or unknown, and the generation, image_digest and config_fingerprint its " +
			"sender gave, each absent where it gave none. limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
		Handler:  s.listDeploysV2,
		Resource: "deploys", Kind: kindCollection,
		Query:    deploysV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[displaymodel.Deploy]{}},
		Refusals: listRefusals(apicode.Refusal{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput}),
	}
})
