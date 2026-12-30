package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first, keyed by kind: an answer item carries the ask.answered event's answer, whether it is still the " +
			"ask's current one, the id of that event, the personal token it was made through, and the caller's agree " +
			"mark on it; a reply item carries the reply. Each item has the ask's question, state, owner, deep link " +
			"and the person it waits on. An item is listed and counted only while the caller's credential sees the " +
			"ask's project. The answers and their marks are read in one snapshot. Needs the person " +
			"scope. limit 1 to 200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  (&server{Server: s}).listMyAnswersV2,
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    myAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[myAnswerItemV2]{}},
		List:     core.ListBoundsForAPI{Default: core.MyAnswersDefaultLimit, Max: core.MyAnswersMaxLimit},
		Refusals: core.ListRefusals(),
	}
})
