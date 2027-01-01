package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/stops", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.DispatchCommand}},
		Sight:    routing.SightOpenOnly,
		Resource: "stops", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The record of the operators' stops of the merge bot's landings, which PATCH /api/v2/settings sets through merge_bot " +
			"(`dispatch merge-bot-stops`): {items, total, next}, newest stop first. Each item names its repository, who stopped the " +
			"landings, when and why, and, once the stop is cleared, who resumed them, when and why. repo (owner/name, in any case) keeps " +
			"one repository's stops. limit is 0 to 200 (default 50), and limit=0 answers total alone, with no items and next null. " +
			"next is the address of the next page, which carries its page_token, and null on the last page; a page_token never expires. " +
			"total counts the stops that match repo, read in one snapshot with the page's items. A repo that is not owner/name is 400 " +
			"INVALID_REPOSITORY, a limit out of range 400 INVALID_LIMIT, a page_token that is no token of this list 400 " +
			"PAGE_TOKEN_INVALID, and one that a read with another repo made 400 PAGE_TOKEN_FILTERS. 404 FEATURE_OFF where this " +
			"Dispatch holds no merge bot records.",
		Handler: (&Server{Server: s}).getMergeBotStops,
		Query:   mergeBotStopsQuery{},
		List:    routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: mergeBotStopRecords{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.LimitRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
