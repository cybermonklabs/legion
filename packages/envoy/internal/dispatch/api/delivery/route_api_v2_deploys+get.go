package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/deploys", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/deploys"),
		Description: "The programs' current deploys in the repository repo= names (owner/repo; any other value, " +
			"none among them, is 400 DEPLOY_INPUT), ordered by program, each with its source, its writer, its " +
			"workflow run attempt, known or unknown, and the generation, image_digest and config_fingerprint its " +
			"sender gave, each absent where it gave none. limit 0 to 200 (default 50; 0 answers the count alone) " +
			"and offset; {items, total, limit, offset, next}, where next is the address of the next page or null.",
		Handler:  (&Server{Server: s}).listDeploysV2,
		Resource: "deploys", Kind: core.KindCollectionForAPI,
		Query:    deploysV2Query{},
		List:     core.ListBounds{Default: core.DefaultListLimit, Max: core.MaxListLimit, Counts: true},
		Orders:   []keyset.Order{deploysByProgram},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: deploysV2Response{}},
		Refusals: core.PagedListRefusals(apicode.Refusal{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput}),
	}
})
