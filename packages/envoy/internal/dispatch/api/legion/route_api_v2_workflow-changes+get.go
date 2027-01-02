package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/issuechanges"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/workflow-changes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightFiltered,
		Resource: "workflow-changes", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: issuechanges.WorkflowChanges +
			" day is the UTC date, YYYY-MM-DD; a missing day or one that " +
			"is no date is 400 INVALID_QUERY.",
		Handler:  (&Server{Server: s}).getWorkflowChanges,
		Query:    workflowChangesQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: workflowChangesV2{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.WorkflowChangesDayInvalid, Code: apicode.InvalidQuery}},
	}
})
