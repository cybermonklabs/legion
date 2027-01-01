package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	entry := issueHandoffListRow(s)
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/handoffs", Versions: core.OnlyV2ForAPI,
		Description: fmt.Sprintf("List the handoffs of the issue that issue names, a closed issue's too. "+
			"phase=<phase> keeps one phase's, and ids=<id>,<id>... keeps those of the issue that it names, 1 to %d whole "+
			"uuids, and leaves out an id that is no handoff of the issue. sort=-created_at (the default: newest first, and of "+
			"two with one time the one with the larger id), created_at, version or -version: "+
			"phase=<phase>&sort=-version&limit=1&include=body reads the phase's latest handoff. "+
			"include=body adds each handoff's text as stored, and for a caller that sent Dispatch-Trees: 1 its field_trees. The "+
			"texts and trees of one answer stop at %d bytes as sent: a handoff whose text and trees would pass that, and each "+
			"one after it, is listed with no body and named in left. The first handoff's text and trees are always there, "+
			"whatever their size, and so can pass it alone. limit 0 to %d "+
			"(default %d), at most %d with include=body, which is its default there too; limit=0 answers the count alone. "+
			"{items, total, next}, total the exact count of the handoffs that the filters keep, and next the address of the next page, "+
			"to be sent as it stands, or null on the last page. A handoff never changes its place in either order, so the pages hold "+
			"each one once, also where others are recorded between two of them. "+
			"Without issue 400 INVALID_QUERY; 400 INVALID_INPUT for a phase that is no lowercase slug and for ids that hold an "+
			"empty id, one id twice or an id that is no whole uuid; 400 CAP_EXCEEDED for more than %d ids; 400 PAGE_TOKEN_INVALID "+
			"for a page_token of another list, and 400 PAGE_TOKEN_FILTERS for one of another query; 404 ISSUE_NOT_FOUND for "+
			"an issue that does not exist.",
			contracts.HandoffBodiesMaxIDs, contracts.HandoffBodiesMaxBytes, core.MaxListLimit, core.DefaultListLimit, routing.IncludedPageMax, contracts.HandoffBodiesMaxIDs),
		Resource: "handoffs", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       handoffListQuery{},
		List:        handoffListBounds,
		Shape:       entry.Shape,
		Refusals:    entry.Refusals,
		RefusalForm: core.RefusalProblem,
		Cases:       core.Cases{"issue": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	}
})

func issueHandoffListRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/handoff-list", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Read:        core.ReadNoHistory,
		Description: "The handoffs of one issue, as GET /api/v2/handoffs lists them.",
		Handler:     (&Server{Server: s}).listHandoffsOfIssue,
		Resource:    "handoffs", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:  issueHandoffListQuery{},
		List:   handoffListBounds,
		Orders: handoffOrders,
		Shape:  core.RouteShape{Status: http.StatusOK, Response: handoffList{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.LimitRefusal, documentkit.IssueMissingRefusal, core.ValuePastBoundRefusal, core.ValueInvalidRefusal,
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
		},
		RefusalForm: core.RefusalProblem,
	}
}
