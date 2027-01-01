package issues

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type launchRetirementInput struct {
	State     string `json:"state" required:"true" enum:"retired,cancelled,checkout_mismatch,sealed"`
	BindingID string `json:"binding_id,omitempty"`
}

type launchStopInput struct {
	BindingID string               `json:"binding_id" required:"true"`
	TeamRun   string               `json:"team_run" required:"true"`
	EndedAt   *time.Time           `json:"ended_at,omitempty"`
	ScopeEnd  *report.TaskScopeEnd `json:"scope_end,omitempty"`
}

var launchEndChoice = core.CaseChoice{
	Fields: []string{"state"}, Names: []string{"retirement", "stopped"},
	Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
		if sent.Text("state") == "stopped" {
			return "stopped", nil
		}
		return "retirement", nil
	},
}

func launchRetirementRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/retirement", Caller: routing.Caller{Kind: routing.CallerReportDaemon},
		Sight: routing.SightPath, OutsideTeam: routing.OutsideTeamOfRun,
		Handler: (&Server{Server: s}).postLaunchRetirement, Resource: "retirement", Kind: routing.KindSingleton, Key: "{run}/{number}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: launchRetirementInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.Retirement{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
	}
}

func (s *Server) postLaunchRetirement(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[launchRetirementInput](r)
	mismatch := input.State == "checkout_mismatch"
	if mismatch != (input.BindingID != "") {
		core.WriteError(w, r, apicode.RunReportInput, "checkout_mismatch names the launch's binding_id, and no other retirement does")
		return
	}
	end := launchRetirement{cancel: input.State == "cancelled", downgrade: input.State == "sealed", binding: input.BindingID}
	if mismatch {
		end.result = input.State
	}
	s.retireReportLaunch(w, r, end)
}

func launchStopRow(s *core.Server) core.RouteRow {
	row := launchExecutionRow(s)
	row.Pattern = "/issues/{key}/runs/{run}/launches/{number}/stop"
	row.Body.Type, row.Handler = launchStopInput{}, (&Server{Server: s}).putLaunchStop
	return row
}

func (s *Server) putLaunchStop(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[launchStopInput](r)
	s.recordLaunchExecution(w, r, report.LaunchExecution{BindingID: input.BindingID, TeamRun: input.TeamRun, EndedAt: input.EndedAt, ScopeEnd: input.ScopeEnd})
}
