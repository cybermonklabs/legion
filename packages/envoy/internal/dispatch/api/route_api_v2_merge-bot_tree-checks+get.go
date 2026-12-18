package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		// The merge queue's own report, as every other merge-bot read is (groups, shadow): a
		// restricted member reads none of them. Its rows are pull-request numbers, heads and
		// queue positions, which no project holds.
		Sight:    sightOpenOnly,
		Resource: "tree-checks", Kind: kindReport, Read: readNoHistory,
		Description: "Reads tested-tree check intents created for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. Each intent includes its immutable subject, ordered member binding, reused staging evidence, current phase, GitHub check, dispatched CI run, send counts and times, including later updates. No intent that day returns an empty tree_checks list. An unread or unfinished result does not assert a passed tree. Bound members contain only public pull-request numbers, heads and queue positions, never private issue rank fields. An instance without the merge-bot record reader returns 404 FEATURE_OFF. This read writes nothing to GitHub.",
		Handler:     s.getMergeBotTreeChecks,
		Query:       mergeBotDayQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: mergeBotTreeChecksV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals:    mergeBotDayRefusals,
	}
})
