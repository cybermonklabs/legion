package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/deploys", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/deploys"),
		Description: "The programs' current deploys in the repository repo= names (owner/repo; any other value, " +
			"none among them, is 400 DEPLOY_INPUT), ordered by program, each with its source, its writer, its " +
			"workflow run attempt, known or unknown, and the generation, image_digest and config_fingerprint its " +
			"sender gave, each absent where it gave none. program, origin_repository_id, run_id, run_attempt and " +
			"record_key together read instead the one row that durable Apply key names, with its receipt and its " +
			"order_outcome, and answer no row where the key holds none; any of the five without the others is 400 " +
			"DEPLOY_INPUT. limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
		Handler:  (&Server{Server: s}).listDeploysV2,
		Resource: "deploys", Kind: routing.KindCollection,
		Query:    deploysV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[model.Deploy]{}},
		Refusals: core.ListRefusals(apicode.Refusal{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput}),
	}
})
