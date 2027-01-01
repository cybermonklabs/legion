package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/design-gate-changes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightFiltered,
		Resource: "design-gate-changes", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The changes of issues' design-gate records in a UTC day, oldest first by changed_at and then id: " +
			"each change's id, its issue and when it changed. An issue's record is its design gates and its publication's " +
			"open; a write that leaves the record as it was, a republish, is no change. The changes of an issue whose " +
			"project the caller does not see are left out. day is the UTC date, YYYY-MM-DD; a missing day or one that is no " +
			"date is 400 INVALID_QUERY.",
		Handler:     (&Server{Server: s}).getDesignGateChanges,
		Query:       designGateChangesQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: designGateChangesV2{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.DesignGateChangesDayInvalid, Code: apicode.InvalidQuery}},
		RefusalForm: routing.RefusalProblem,
	}
})
