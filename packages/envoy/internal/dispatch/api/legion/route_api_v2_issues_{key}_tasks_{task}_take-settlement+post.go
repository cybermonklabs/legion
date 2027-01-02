package legion

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take-settlement", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamOfTake, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Description: "Recover the answer of an outside team's exact ordinary Take, or record a refusal if its repository or architect no longer matches. An unanswered current request stays unanswered. This call never takes a task.",
		Handler:     (&Server{Server: s}).settleOutsideTake, Resource: "take-settlement", Kind: routing.KindSingleton, Key: "{task}",
		Body:         routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskTakeSettlementRequest{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskTakeSettlement{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.ValueInvalidRefusal,
			legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, core.ProjectNotCoveredRefusal},
	}
})

func (s *Server) settleOutsideTake(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[report.TaskTakeSettlementRequest](r)
	team := taskTeam{issue: input.TeamIssue}
	s.mutateTeamTask(w, r, &team, false, nil, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		take := input.TaskTake
		if take.TeamIssue == "" || take.TeamIssue == workflow.Issue || take.ReadinessRevision < 1 ||
			take.Capability == nil || take.Capability.Repository == "" || take.Capability.Role == "" ||
			take.HeldAttempt != "" || take.Retry != nil {
			return nil, false, core.Errorf(apicode.InvalidInput, "settlement requires the saved ordinary outside Take")
		}
		var err error
		if take.TeamRun, err = core.RunReportUUID("team_run", take.TeamRun); err != nil {
			return nil, false, core.Errorf(apicode.InvalidInput, "team_run must be a nonzero UUID")
		}
		if take.RequestID, err = core.RunReportUUID("request_id", take.RequestID); err != nil {
			return nil, false, core.Errorf(apicode.InvalidInput, "request_id must be a nonzero UUID")
		}
		actor := report.TaskTake{TeamIssue: take.TeamIssue, TeamRun: take.TeamRun, ArchitectSession: input.CurrentArchitectSession}
		project := writer.CallerProject.Key()
		plan, err := authorizedOutsideTeamPlan(ctx, tx, actor, project, true, team.absentWhenLocked)
		if err != nil {
			return nil, false, err
		}
		if plan == "" {
			if err := core.RequireActiveTaskIssue(ctx, tx, take.TeamIssue); err != nil {
				return nil, false, err
			}
		}
		answer, err := workflow.SettleOutsideTake(ctx, tx, task, project, plan, actor.ArchitectSession, take, false)
		return answer, false, err
	})
}
