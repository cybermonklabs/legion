package legion

import (
	"cmp"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/waits/{id}", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionTool, core.LegionWorker, core.Launcher, core.LegionDaemon}},
		Description: "Keep a wait under an id that the caller chose. Without state, or with declared, the issue's current architect waits on one revision of an ask of this issue, " +
			"with its proven session, until the first matching action or the optional deadline. A daemon declares the wait of an exact current task launch in task_wait. " +
			"With ended, the same caller says that it took the answer (answer_event_id) or the passed deadline (deadline_event_id), or ends the launch's wait. " +
			"A repeat must match the first declaration. It never opens an ended wait again.",
		Resource: "waits", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.WaitInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		By: core.CaseChoice{Fields: []string{"state"}, Names: []string{"declared", "ended"}, Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
			return cmp.Or(sent.Text("state"), "declared"), nil
		}},
		Cases: core.Cases{
			"declared": {Entry: declareWaitRow(s), Takes: []string{"state"}},
			"ended":    {Entry: endWaitRow(s), Takes: []string{"state"}},
		},
	}
})
