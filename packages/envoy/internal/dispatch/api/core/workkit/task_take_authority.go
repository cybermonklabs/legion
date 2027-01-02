package workkit

import (
	"cmp"
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TaskSourceScope(ctx context.Context, q wirekit.Queryer, writer IssueWriter, issue string) error {
	project, private, err := sightkit.IssueProject(ctx, q, issue)
	if err != nil {
		return err
	}
	if private && !writer.CallerProject.Allows(project) {
		return sightkit.OutsideProjectScopeError(writer.CallerProject)
	}
	return nil
}

func RequireTaskPlanSelection(ctx context.Context, q wirekit.Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string) error {
	if err := TaskSourceScope(ctx, q, writer, issue); err != nil {
		return err
	}
	held, err := sightkit.ReadTaskPlanHolder(ctx, q, issue)
	if err != nil {
		return err
	}
	if !held.Recorded {
		if planAttempt == "" && writer.ProvesProjectDaemon(project) {
			return nil
		}
		return wirekit.Errorf(apicode.RunReportForbidden, "take the issue's plan task before writing its plan")
	}
	if !held.Current || planAttempt != "" && planAttempt != held.Attempt {
		return ErrReportStale
	}
	if held.TeamIssue != issue {
		attempt, err := sightkit.ActiveTaskTeamRun(ctx, q, held.TeamIssue, held.TeamProject, held.TeamRun)
		if err != nil {
			return err
		}
		if attempt != held.TeamPlanAttempt {
			return ErrReportStale
		}
	} else if err := sightkit.RequireActiveTaskIssue(ctx, q, issue); err != nil {
		return err
	}
	architect, err := sightkit.CurrentTaskArchitect(ctx, q, held.TeamIssue)
	if err != nil {
		return err
	}
	if architect == "" {
		return wirekit.Errorf(apicode.RunReportForbidden, "the plan holder needs its proven current architect")
	}
	if planAttempt != "" && architectSession == architect && writer.ProvesProjectDaemon(held.TeamProject) {
		return nil
	}
	if writer.Caller.ID == architect && writer.Caller.Proven && callerkit.CredentialProvesSession(writer.Caller) &&
		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject.Is(held.TeamProject) {
		return nil
	}
	return sightkit.ErrNotPlanArchitect
}

// RequireTaskPlanVersion is RequireTaskPlanSelection for the version tasks. Where the caller is not
// the plan holder's current architect, its refusal also names each task of the selected plan that the
// version changes or removes, if the caller can read the issue. Nil tasks, a write that is no plan of
// tasks, names none.
func RequireTaskPlanVersion(ctx context.Context, q wirekit.Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string, tasks []workflowstore.PlanTask) error {
	refusal := RequireTaskPlanSelection(ctx, q, writer, issue, project, planAttempt, architectSession)
	if refusal != sightkit.ErrNotPlanArchitect || tasks == nil {
		return refusal
	}
	held, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return err
	}
	changed := held.TasksChangedBy(tasks)
	if len(changed) == 0 {
		return refusal
	}
	visible, err := IssuesVisibleTo(ctx, q, writer.CallerProject, []string{issue})
	if err != nil || !visible[issue] {
		return cmp.Or(err, refusal)
	}
	named := "task " + changed[0]
	if len(changed) > 1 {
		named = "tasks " + strings.Join(changed, ", ")
	}
	return wirekit.Errorf(apicode.RunReportForbidden, "%s, so this version cannot change or remove %s of %s", sightkit.ErrNotPlanArchitect.Message, named, issue)
}
