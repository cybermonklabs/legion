package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/deploys", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  s.declaredRead("GET /api/v1/deploys"),
		Description: "The programs' current deploys in the repository repo= names (owner/repo; any other value, " +
			"none among them, is 400 DEPLOY_INPUT), ordered by program, each with its source, its writer, its " +
			"workflow run attempt, known or unknown, and the generation, image_digest and config_fingerprint its " +
			"sender gave, each absent where it gave none. program, origin_repository_id, run_id, run_attempt and " +
			"record_key together read instead the one row that durable Apply key names, with its receipt and its " +
			"order_outcome, and answer no row where the key holds none; any of the five without the others is 400 " +
			"DEPLOY_INPUT. limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
		Handler:  s.listDeploysV2,
		Resource: "deploys", Kind: kindCollection,
		Query:    deploysV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[displaymodel.Deploy]{}},
		Refusals: listRefusals(apicode.Refusal{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput}),
	}
})
