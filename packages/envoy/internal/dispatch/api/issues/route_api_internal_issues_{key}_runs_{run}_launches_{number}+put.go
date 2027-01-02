package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "Confirm a launch as the proven daemon that executes its run: which process works, the session of its worker and the text of its task. " +
			"Launch numbers increase within a run, and a repeat never opens an ended launch again. A saved text never changes, and each answer gives the one that Dispatch holds. " +
			"With execution_model, note the model that the worker runs on, which takes team_run and binding_id and nothing else. Another model than the noted one is refused.",
		Resource: "launches", Kind: routing.KindItem, Key: "{run}/{number}",
		Query: runLaunchBindingQuery{},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.LaunchInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.Confirmation{}},
		By:    core.CaseChoice{Sent: []string{"execution_model"}, None: "binding"},
		Cases: core.Cases{
			"binding":         {Entry: bindLaunchRow(s)},
			"execution_model": {Entry: launchModelRow(s)},
		},
	}
})

type launchModelInput struct {
	BindingID      string  `json:"binding_id" required:"true"`
	TeamRun        string  `json:"team_run" required:"true"`
	ExecutionModel *string `json:"execution_model" required:"true"`
}

func launchModelRow(s *core.Server) core.RouteRow {
	row := launchExecutionRow(s)
	row.Pattern = "/issues/{key}/runs/{run}/launches/{number}/model"
	row.Body.Type, row.Handler = launchModelInput{}, (&Server{Server: s}).putLaunchModel
	return row
}

func (s *Server) putLaunchModel(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[launchModelInput](r)
	s.recordLaunchExecution(w, r, report.LaunchExecution{BindingID: input.BindingID, TeamRun: input.TeamRun, ExecutionModel: input.ExecutionModel})
}
