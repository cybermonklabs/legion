package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Method:     http.MethodGet, Pattern: "/merge-bot/tree-checks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:    sightOpenOnly,
		Resource: "tree-checks", Kind: kindReport, Read: readNoHistory,
		Description: "Reads tested-tree check intents created for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. Each intent includes its immutable subject, ordered member binding, reused staging evidence, current phase, GitHub check, dispatched CI run, send counts and times, including later updates. No intent that day returns an empty tree_checks list. An unread or unfinished result does not assert a passed tree. Bound members contain only public pull-request numbers, heads and queue positions, never private issue rank fields. An intent that lists a pull request the caller cannot read is omitted whole, with its counts. A retained intent does not name an unreadable staging. A repository hidden from the caller answers as an unknown repository, with an empty list. An instance without the merge-bot record reader returns 404 FEATURE_OFF. This read writes nothing to GitHub.",
		Handler:     s.getMergeBotTreeChecks,
		Query:       mergeBotDayQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: mergeBotTreeChecksV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals:    mergeBotDayRefusals,
	}
})
