package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  s.DeclaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (an ask.answered event's answer, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, state, owner and deep link. Needs the person scope. limit 1 to " +
			"200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  (&server{Server: s}).listMyAnswersV2,
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:       myAnswersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.MyAnswerItem]{}},
		List:        core.ListBoundsForAPI{Default: core.MyAnswersDefaultLimit, Max: core.MyAnswersMaxLimit},
		Refusals:    core.ListRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
