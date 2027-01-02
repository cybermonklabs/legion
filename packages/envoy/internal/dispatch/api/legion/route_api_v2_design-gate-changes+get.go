package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/issuechanges"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/design-gate-changes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightFiltered,
		Resource: "design-gate-changes", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: issuechanges.DesignGateChanges +
			" day is the UTC date, YYYY-MM-DD; a missing day or one that is no " +
			"date is 400 INVALID_QUERY.",
		Handler:  (&Server{Server: s}).getDesignGateChanges,
		Query:    designGateChangesQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: designGateChangesV2{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.DesignGateChangesDayInvalid, Code: apicode.InvalidQuery}},
	}
})
