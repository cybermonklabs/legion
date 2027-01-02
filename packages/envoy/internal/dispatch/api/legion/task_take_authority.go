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

func authorizeTaskTake(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, input workflowstore.TaskTake, tookNativePlan *bool, requireArchitectSession bool, team taskTeam) (workflowstore.TaskAuthority, error) {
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
	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) && !team.leads(writer) {
		return authority, legionkit.ErrReportDaemon
	}
	attempt, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject.Key(), requireArchitectSession, team.absentWhenLocked)
	if err != nil {
		return authority, err
	}
	repository := workflow.TaskSourceRepository(task)
	if input.Capability == nil || input.Capability.Role != task.Role || repository == "" || !strings.EqualFold(repository, input.Capability.Repository) {
		return authority, core.Errorf(apicode.RunReportForbidden, "the taking daemon must confirm access and tools for the source task's repository and role")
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
	if attempt == "" {
		attempt, err = takeNativeTeamPlan(ctx, tx, writer, input, team)
		if err != nil {
			return authority, err
		}
		*tookNativePlan = true
	}
	return workflowstore.TaskAuthority{TeamIssue: input.TeamIssue, TeamPlanAttempt: attempt, Capability: input.Capability}, nil
}

// leads reports whether writer is the architect whose own team the take is for.
func (team taskTeam) leads(writer core.IssueWriter) bool {
	return team.architect != "" && team.architect == writer.ProvenSession()
}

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

func takeNativeTeamPlan(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, input workflowstore.TaskTake, taking taskTeam) (string, error) {
	if err := core.RequireActiveTaskIssue(ctx, tx, input.TeamIssue); err != nil {
		return "", err
	}
	team, err := workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContext(ctx, writer.CallerProject), tx, input.TeamIssue)
	if err != nil {
		return "", err
	}
	slot, definition := team.MatchTask(workflowstore.PlanningTaskKey)
	if !writer.ProvesProjectDaemon(team.Project) && !taking.leads(writer) || slot == nil || definition == nil || !slot.Ready {
		return "", core.Errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	grant, changed, err := team.Take(ctx, tx, slot.Key, team.Project, workflowstore.TaskTake{
		TeamRun: input.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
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
