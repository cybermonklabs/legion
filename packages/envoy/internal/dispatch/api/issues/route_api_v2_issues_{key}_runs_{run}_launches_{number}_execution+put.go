package issues

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}/execution", Caller: routing.Caller{Kind: routing.CallerTaskExecutionDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: "Record execution observations for an exact task launch, even after it retires. The proven executing daemon supplies " +
			"the stored team run and binding ID. Outside task release requires distinct scope evidence: an exact stopped generation or a fenced launch that never started. " +
			"Repeating the same observation succeeds; replacing it is refused.",
		Handler: (&Server{Server: s}).putTaskLaunchExecution, Resource: "launch-execution", Kind: routing.KindSingleton,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: report.LaunchExecution{}}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.LaunchExecutionReceipt{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true, NoCommand: "program-only:launch-execution",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal},
	}
})

func (s *Server) putTaskLaunchExecution(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, false, s.recordTaskLaunchExecution(r.PathValue("number"), core.V2Body[report.LaunchExecution](r)))
}

func (s *Server) recordTaskLaunchExecution(named string, input report.LaunchExecution) func(*runReportWrite) (any, error) {
	return func(write *runReportWrite) (any, error) {
		number, err := runReportLaunchNumber(named)
		if err != nil {
			return nil, err
		}
		if input.BindingID, err = core.RunReportUUID("binding_id", input.BindingID); err != nil {
			return nil, err
		}
		if input.TeamRun, err = core.RunReportUUID("team_run", input.TeamRun); err != nil {
			return nil, err
		}
		if input.ExecutionModel == nil && input.EndedAt == nil && input.ScopeEnd == nil ||
			input.ExecutionModel != nil && !contracts.StepAgentTextHolds(*input.ExecutionModel) ||
			input.EndedAt != nil && input.EndedAt.IsZero() {
			return nil, core.Errorf(apicode.RunReportInput, "an execution observation requires a model name, a nonzero end time, or scope evidence")
		}
		if input.EndedAt != nil {
			// Keep exact replay consistent with PostgreSQL's timestamp precision.
			input.EndedAt = new(input.EndedAt.UTC().Truncate(time.Microsecond))
		}
		ctx := write.ctx
		task, changed, ended, err := workflowstore.RecordTaskLaunchExecution(ctx, write.tx, write.Issue, write.Run, number, write.writer.CallerProject.Key(), input)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, legionkit.ErrReportMissing
		case errors.Is(err, workflowstore.ErrTaskExecutionAuthority):
			return nil, core.Errorf(apicode.RunReportForbidden, "%s", err)
		case errors.Is(err, workflowstore.ErrTaskScopeInput):
			return nil, core.Errorf(apicode.RunReportInput, "%s", err)
		case errors.Is(err, workflowstore.ErrTaskStale):
			return nil, core.ErrReportStale
		case errors.Is(err, workflowstore.ErrTaskExecutionConflict), errors.Is(err, workflowstore.ErrTaskScopeConflict):
			return nil, core.Errorf(apicode.RunReportConflict, "%s", err)
		case err != nil:
			return nil, legionkit.TaskWriteError(err)
		}
		// The receipt echoes the scope evidence at PostgreSQL's precision, so an exact replay
		// compares equal; Dispatch keeps the launch's own session with the stored copy.
		receipt := report.LaunchExecutionReceipt{}
		if proof := input.ScopeEnd; proof != nil {
			echo := *proof
			echo.At = echo.At.UTC().Truncate(time.Microsecond)
			receipt.ScopeEnd = &echo
		}
		// The issue's readers need a wake. A private executing daemon's identity is not part of it.
		actor := model.Actor{Kind: "system", ID: "legion-launch-execution"}
		if ended {
			end := report.LaunchEnd{Attempt: write.Run, Number: number}
			released, err := s.settleEndedMergerCI(ctx, write.tx, write.Issue, end, write.writer.CallerProject, actor)
			if err != nil {
				return nil, err
			}
			write.events = append(write.events, released...)
		}
		if !changed {
			return receipt, nil
		}
		event, err := s.AppendEvent(ctx, write.tx, model.WorkflowTaskChanged.New(
			core.IssueOwner(write.Issue).Event(actor), actor, report.TaskChanged{Task: task}))
		if err != nil {
			return nil, err
		}
		write.events = append(write.events, event)
		return receipt, nil
	}
}
