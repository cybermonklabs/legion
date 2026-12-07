package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/groups", Auth: authAny, Versions: onlyV2,
		Resource: "groups", Kind: kindReport, Read: readNoHistory,
		Description: "Not built yet: every authenticated request is answered 501 NOT_BUILT, and the read reads " +
			"nothing. Once built, the groups of ready pull requests the merge bot chose for repo (owner/name) at the " +
			"passes of the merge window on day (YYYY-MM-DD, UTC), oldest first: each group's id, the pass's time, " +
			"the base it is built on, its members in order with their delivery ranks, its size N, the failure rate " +
			"p it read and the sample p was read over, the pull requests it left out with why, and its mode.",
		Handler:  s.mergeBotNotBuilt,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotGroupsV2{}, Also: mergeBotNotBuiltAnswers},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, mergeBotNotBuiltRefusal},
	}
})
