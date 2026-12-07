package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/shadow", Auth: authAny, Versions: onlyV2,
		Resource: "shadow", Kind: kindReport, Read: readNoHistory,
		Description: "Not built yet: every authenticated request is answered 501 NOT_BUILT, and the read reads " +
			"nothing. Once built, the merge bot's print-only day of repo (owner/name) on day (YYYY-MM-DD, UTC): the " +
			"groups the bot recorded beside GitHub's merge-group runs of that day, from the queue reads that hold " +
			"which pull requests each merge group held and the outcome of each pull-request head that ended.",
		Handler:  s.mergeBotNotBuilt,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotShadowV2{}, Also: mergeBotNotBuiltAnswers},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, mergeBotNotBuiltRefusal},
	}
})
