package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/my-answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "The caller's own answers and replies on one ask, newest first. Each answer names its original " +
			"answer event ID. The limit is 1 to 200, with a default of 50.",
		Handler:  (&server{Server: s}).listMyAskAnswersV2,
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    myAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[myAskAnswerRow]{}},
		List:     core.ListBoundsForAPI{Default: core.MyAnswersDefaultLimit, Max: core.MyAnswersMaxLimit},
		IDs:      v2AskIDs(),
		Refusals: append(core.ListRefusals(), core.AskMissingRefusal),
	}
})
