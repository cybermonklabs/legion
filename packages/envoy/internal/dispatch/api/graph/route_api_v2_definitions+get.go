package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  core.ReadNoHistory,
		Description: "The caller's own definitions (POST /definitions), one page of them: {items, total, next}, no other person's. items holds " +
			"limit of them (0 to 200, default 50), and total counts all that the caller has: limit=0 answers that " +
			"count alone. sort=-created_at, the default, lists the newest first and sort=created_at the oldest: a definition that " +
			"stands from the first page to the last comes exactly once. next is the address of the next page, to be sent as it " +
			"stands, and null on the last page. It needs the person scope.",
		Handler:  (&Server{Server: s}).listDefinitions,
		Resource: "definitions", Kind: core.KindCollectionForAPI,
		List:   core.ListBoundsForAPI{Default: core.DefaultListLimit, Max: core.MaxListLimitForAPI, Counts: true},
		Orders: definitionOrders,
		Query:  definitionsQuery{},
		Shape:  core.RouteShape{Status: http.StatusOK, Response: DefinitionList{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.LimitRefusal, core.ActingSessionMismatchRefusal,
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
		},
		RefusalForm: core.RefusalProblem,
	}
})
