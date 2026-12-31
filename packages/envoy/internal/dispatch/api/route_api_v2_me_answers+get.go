package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:     core.SightUntilPrivateForAPI,
		Read:      s.DeclaredRead("GET /api/v1/me/answers"),
		NoSession: true,
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (with the original ask.answered event ID, its recorded act, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, state, owner and deep link. Use session for the recorded session " +
			"and token_id for the stable ID of the recorded credential. When both are supplied, each row must match both. " +
			"Dispatch uses the credential to identify the caller and determine access. Needs the person scope. " +
			"Use limit 1 to 200 (default 50) and offset. Returns {items, total, limit, offset}.",
		Handler:  (&server{Server: s}).listMyAnswersV2,
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    myAskAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.MyAnswerItem]{}},
		List:     core.ListBoundsForAPI{Default: core.MyAnswersDefaultLimit, Max: core.MyAnswersMaxLimit},
		Refusals: core.ListRefusals(),
	}
})
