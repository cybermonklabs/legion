package api

import (
	"net/http"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  s.declaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (an ask.answered event's answer, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, state, owner and deep link. Needs the person scope. limit 1 to " +
			"200 (default 50) and offset; {items, total, limit, offset}.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			s.askRoutes().ListMyAnswersV2(w, r, v2Query[askroutes.MyAnswersV2Query](r))
		},
		Resource: "answers", Kind: kindCollection,
		Query:    askroutes.MyAnswersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[displaymodel.MyAnswerItem]{}},
		List:     listBounds{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals: listRefusals(),
	}
})
