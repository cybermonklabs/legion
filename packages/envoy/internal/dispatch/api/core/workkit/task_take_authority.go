package workkit

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// provesArchitect reports whether the request's own login proves the session architect in project.
func (writer IssueWriter) provesArchitect(architect, project string) bool {
	return writer.Caller.ID == architect && writer.Caller.Proven && callerkit.CredentialProvesSession(writer.Caller) &&
		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject.Is(project)
}

// nearestPlanArchitect answers the current architect of issue or, where Dispatch recorded none for it, of the nearest
// issue above it in its project that has one, and the issue that the architect works for. The session is empty where the
// project's daemon did not prove it, and both are empty where no issue on the way up has an architect.
func nearestPlanArchitect(ctx context.Context, q wirekit.Queryer, issue string) (session, of string, err error) {
	var proven bool
	err = q.QueryRow(ctx, `with recursive c as (
		select key, parent_key, project_key, 0 as depth from issues where key = $1
		union all
		select p.key, p.parent_key, p.project_key, c.depth + 1 from c join issues p on p.key = c.parent_key and `+refs.IssueParentInProject+`
		where c.depth < `+ParentDepthCapSQL+`
	)
	select holder.session, c.key, holder.daemon_proven from c cross join lateral (
		select session, daemon_proven from issue_role_session_holders
		where issue_key = c.key and role = 'architect'
		order by works_step desc, recorded_at desc, session collate "C" desc limit 1
	) holder order by c.depth limit 1`, issue).Scan(&session, &of, &proven)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if !proven {
		session = ""
	}
	return session, of, err
}

// architectSelectsUntakenPlan reports whether the request's own login may select the plan of issue, whose plan task no
// team holds: the issue's current architect while the issue runs, or, for an open issue without an architect of its
// own, the nearest architect above it.
func ArchitectSelectsUntakenPlan(ctx context.Context, q wirekit.Queryer, writer IssueWriter, issue, project string) (bool, error) {
	architect, of, err := nearestPlanArchitect(ctx, q, issue)
	if err != nil || architect == "" || !writer.provesArchitect(architect, project) {
		return false, err
	}
	if of == issue {
		return true, sightkit.RequireActiveTaskIssue(ctx, q, issue)
	}
	var open bool
	err = q.QueryRow(ctx, `select closed_at is null from issues where key = $1`, issue).Scan(&open)
	return open, err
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
		if planAttempt == "" {
			if writer.ProvesProjectDaemon(project) {
				return nil
			}
			if allowed, err := ArchitectSelectsUntakenPlan(ctx, q, writer, issue, project); allowed || err != nil {
				return err
			}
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
	if writer.provesArchitect(architect, held.TeamProject) {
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
