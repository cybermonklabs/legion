package legion

import (
	"context"

	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func authorizeTaskTake(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, input workflowstore.TaskTake, tookNativePlan *bool, requireArchitectSession, teamAbsentWhenLocked bool) (workflowstore.TaskAuthority, error) {
	var authority workflowstore.TaskAuthority
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		if !writer.ProvesProjectDaemon(workflow.Project) || slices.Contains(model.IssueStatusesParked, workflow.Status) || input.Capability != nil {
			return authority, legionkit.ErrReportDaemon
		}
		if task.TaskKey() == workflowstore.PlanningTaskKey {
			return authority, core.RequireActiveTaskIssue(ctx, tx, workflow.Issue)
		}
		if held := workflow.Attempt(workflow.PlanCustody.Attempt); held != nil {
			if !held.Current || held.TeamProject != workflow.Project || held.TeamRun != input.TeamRun || held.TeamIssue != "" {
				return authority, core.Errorf(apicode.RunReportForbidden, "the local take requires the current plan team's run")
			}
			attempt, err := core.ActiveTaskTeamRun(ctx, tx, workflow.Issue, workflow.Project, input.TeamRun)
			if err != nil {
				return authority, err
			}
			authority.TeamIssue, authority.TeamPlanAttempt = workflow.Issue, attempt
		}
		if workflow.PlanCustody.Attempt == "" && workflow.PlanCustody.ReleaseID != "" {
			return authority, core.Errorf(apicode.RunReportForbidden, "take the released plan task before starting work for the local issue")
		}
		return authority, nil
	}
	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		return authority, legionkit.ErrReportDaemon
	}
	attempt, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject.Key(), requireArchitectSession, teamAbsentWhenLocked)
	if err != nil {
		return authority, err
	}
	repository := workflow.TaskTakeRepository(task)
	if input.Capability == nil || input.Capability.Role != task.Role || repository == "" || input.Capability.Repository == "" {
		return authority, errTaskTakeCapability
	}
	if task.TaskKey() == workflowstore.PlanningTaskKey &&
		workflow.PlanCustody.Attempt == "" && workflow.PlanCustody.ReleaseID == "" &&
		workflow.Open && slices.Contains(model.IssueStatusesInFlight, workflow.Status) {
		architect, _, err := core.RecordedTaskArchitect(ctx, tx, workflow.Issue)
		if err != nil {
			return authority, err
		}
		if architect != "" {
			return authority, core.Errorf(apicode.RunReportConflict, "the original source architect still holds its plan")
		}
	}
	var native *workflowstore.TaskWorkflow
	if attempt == "" {
		native, err = readyNativeTeamPlan(ctx, tx, writer, input.TeamIssue)
		if err != nil {
			return authority, err
		}
	}
	if !strings.EqualFold(repository, input.Capability.Repository) {
		if input.ArchitectSession == "" {
			return authority, errTaskTakeCapability
		}
		answer, err := workflow.SettleOutsideTake(ctx, tx, task.TaskKey(), writer.CallerProject.Key(), attempt, input.ArchitectSession, input, true)
		if err != nil {
			return authority, err
		}
		if answer.Refusal == "" {
			return authority, errTaskTakeCapability
		}
		return authority, &workflowstore.TaskTakeSuperseded{Reason: answer.Refusal}
	}
	if native != nil {
		attempt, err = takeNativeTeamPlan(ctx, tx, native, input.TeamRun)
		if err != nil {
			return authority, err
		}
		*tookNativePlan = true
	}
	return workflowstore.TaskAuthority{TeamIssue: input.TeamIssue, TeamPlanAttempt: attempt, Capability: input.Capability}, nil
}

var errTaskTakeCapability = core.Errorf(apicode.RunReportForbidden, "the taking daemon must confirm access and tools for the source task's repository and role")

func (s *Server) requiresOutsideTaskArchitectSession(r *http.Request) bool {
	if !s.Deps.AllowOmittedArchitectSession {
		return true
	}
	decoded, _ := core.DecodedV2(r)
	for key := range decoded.Members {
		if strings.EqualFold(key, "architect_session") {
			return true
		}
	}
	return false
}

func authorizedOutsideTeamPlan(ctx context.Context, tx pgx.Tx, input workflowstore.TaskTake, project string, requireArchitectSession, teamAbsentWhenLocked bool) (string, error) {
	if teamAbsentWhenLocked {
		return "", errTaskTeamIssue
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, input.TeamIssue)
	if err != nil {
		return "", err
	}
	omitted := !requireArchitectSession && input.ArchitectSession == ""
	if architect == "" || !omitted && architect != input.ArchitectSession {
		return "", core.Errorf(apicode.RunReportForbidden, "the take requires the executing team's proven current architect session")
	}
	attempt, err := core.ReadActiveTaskTeamRun(ctx, tx, input.TeamIssue, project, input.TeamRun)
	if err == nil && omitted && attempt == "" {
		return "", core.Errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	return attempt, err
}

func readyNativeTeamPlan(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, teamIssue string) (*workflowstore.TaskWorkflow, error) {
	if err := core.RequireActiveTaskIssue(ctx, tx, teamIssue); err != nil {
		return nil, err
	}
	team, err := workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContext(ctx, writer.CallerProject), tx, teamIssue)
	if err != nil {
		return nil, err
	}
	slot, definition := team.MatchTask(workflowstore.PlanningTaskKey)
	if !writer.ProvesProjectDaemon(team.Project) || slot == nil || definition == nil || !slot.Ready {
		return nil, core.Errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	return team, nil
}

func takeNativeTeamPlan(ctx context.Context, tx pgx.Tx, team *workflowstore.TaskWorkflow, teamRun string) (string, error) {
	slot, definition := team.MatchTask(workflowstore.PlanningTaskKey)
	grant, changed, err := team.Take(ctx, tx, slot.Key, team.Project, workflowstore.TaskTake{
		TeamRun: teamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
	}, workflowstore.TaskAuthority{}, false, nil, func() error {
		return legionkit.RequireTaskSourceApproval(ctx, tx, team, *definition)
	})
	if err != nil {
		return "", err
	}
	if !changed {
		return "", workflowstore.ErrTaskStale
	}
	return grant.Attempt, nil
}
