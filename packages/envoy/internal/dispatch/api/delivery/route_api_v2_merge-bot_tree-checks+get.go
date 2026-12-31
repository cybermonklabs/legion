package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "tree-checks", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "Reads tested-tree check intents created for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. Each intent includes its immutable subject, ordered member binding, reused staging evidence, current phase, GitHub check, dispatched CI run, send counts and times, including later updates. No intent that day returns an empty tree_checks list. An unread or unfinished result does not assert a passed tree. Bound members contain only public pull-request numbers, heads and queue positions, never private issue rank fields. An instance without the merge-bot record reader returns 404 FEATURE_OFF. This read writes nothing to GitHub.",
		Handler:     (&Server{Server: s}).getMergeBotTreeChecks,
		Query:       mergeBotDayQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: mergeBotTreeChecksV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals:    mergeBotDayRefusals,
		RefusalForm: routing.RefusalProblem,
	}
})
