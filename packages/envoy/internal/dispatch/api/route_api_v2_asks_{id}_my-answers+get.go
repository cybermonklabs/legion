package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/my-answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:     core.SightPathForAPI,
		Read:      core.ReadNoHistory,
		NoSession: true,
		Description: "The caller's own answers and replies on one ask, newest first. Each answer names its original " +
			"answer event ID. Use session for the recorded session and token_id for the stable ID of the " +
			"recorded credential. When both are supplied, each row must match both. The filters leave the " +
			"caller's identity and visibility unchanged. The limit is 1 to 200, with a default of 50.",
		Handler:  (&server{Server: s}).listMyAskAnswersV2,
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    myAskAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[myAskAnswerRow]{}},
		List:     core.ListBoundsForAPI{Default: core.MyAnswersDefaultLimit, Max: core.MyAnswersMaxLimit},
		IDs:      v2AskIDs(),
		Refusals: append(core.ListRefusals(), core.AskMissingRefusal),
	}
})
