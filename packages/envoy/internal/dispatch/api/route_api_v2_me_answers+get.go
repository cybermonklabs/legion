package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/answers", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (an ask.answered event's answer, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, state, owner and deep link. Needs the person scope. limit 1 to " +
			"200 (default 50) and offset. Each item retains the answer or reply values, current flag, display trees, " +
			"and optional project and whole-tree root. Restoring an answered block adds no answer event. " +
			"Order is recorded time descending, then global event id and reply id descending, with nulls last. " +
			historyV2Description,
		Handler:  s.listMyAnswersV2,
		Resource: "answers", Kind: kindCollection, TimeFields: []string{"at"},
		Query:        historyV2Query{},
		Shape:        routeShape{Status: http.StatusOK, Response: page[displaymodel.MyAnswerItem]{}},
		List:         listBounds{Default: myAnswersDefaultLimit, Max: myAnswersMaxLimit},
		CrossProject: true,
		OAuthScopes:  v2PersonScope,
		Refusals:     listRefusals(),
	}
})
