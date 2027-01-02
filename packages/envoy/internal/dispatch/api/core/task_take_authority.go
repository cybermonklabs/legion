package core

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TaskSourceScope(ctx context.Context, q Queryer, writer IssueWriter, issue string) error {
	project, private, err := IssueProject(ctx, q, issue)
	if err != nil {
		return err
	}
	if private && !writer.CallerProject.Allows(project) {
		return OutsideProjectScopeError(writer.CallerProject)
	}
	return nil
}

// provesArchitect reports whether the request's own login proves the session architect in project.
func (writer IssueWriter) provesArchitect(architect, project string) bool {
	return writer.Caller.ID == architect && writer.Caller.Proven && CredentialProvesSession(writer.Caller) &&
		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject.Is(project)
}

// architectSelectsUntakenPlan reports whether the request's own login may select the plan of issue, whose plan task no
// team holds: the issue's current architect while the issue runs, or, for an open issue without an architect of its
// own, the nearest architect above it.
func architectSelectsUntakenPlan(ctx context.Context, q Queryer, writer IssueWriter, issue, project string) (bool, error) {
	architect, of, err := nearestPlanArchitect(ctx, q, issue)
	if err != nil || architect == "" || !writer.provesArchitect(architect, project) {
		return false, err
	}
	if of == issue {
		return true, RequireActiveTaskIssue(ctx, q, issue)
	}
	var open bool
	err = q.QueryRow(ctx, `select closed_at is null from issues where key = $1`, issue).Scan(&open)
	return open, err
}

func RequireTaskPlanSelection(ctx context.Context, q Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string) error {
	_, err := taskPlanSelector(ctx, q, writer, issue, project, planAttempt, architectSession)
	return err
}

func taskPlanSelector(ctx context.Context, q Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string) (string, error) {
	if err := TaskSourceScope(ctx, q, writer, issue); err != nil {
		return "", err
	}
	held, err := ReadTaskPlanHolder(ctx, q, issue)
	if err != nil {
		return "", err
	}
	if !held.Recorded {
		if planAttempt == "" {
			if writer.ProvesProjectDaemon(project) {
				if architectSession == "" {
					return "", nil
				}
				return relayedTreeArchitect(ctx, q, issue, architectSession)
			}
			if allowed, err := architectSelectsUntakenPlan(ctx, q, writer, issue, project); allowed || err != nil {
				return "", err
			}
		}
		return "", Errorf(apicode.RunReportForbidden, "take the issue's plan task before writing its plan")
	}
	if !held.Current || planAttempt != "" && planAttempt != held.Attempt {
		return "", ErrReportStale
	}
	if held.TeamIssue != issue {
		attempt, err := ActiveTaskTeamRun(ctx, q, held.TeamIssue, held.TeamProject, held.TeamRun)
		if err != nil {
			return "", err
		}
		if attempt != held.TeamPlanAttempt {
			return "", ErrReportStale
		}
	} else if err := RequireActiveTaskIssue(ctx, q, issue); err != nil {
		return "", err
	}
	architect, err := CurrentTaskArchitect(ctx, q, held.TeamIssue)
	if err != nil {
		return "", err
	}
	if architect == "" {
		return "", Errorf(apicode.RunReportForbidden, "the plan holder needs its proven current architect")
	}
	selector := architect
	if held.TeamProject != project {
		selector = ""
	}
	if planAttempt != "" && architectSession == architect && writer.ProvesProjectDaemon(held.TeamProject) {
		return selector, nil
	}
	if writer.provesArchitect(architect, held.TeamProject) {
		return selector, nil
	}
	return "", errNotPlanArchitect
}

var planAncestrySQL = `with recursive tree as (
		select c.key, c.parent_key, c.project_key, 0 as depth from issues c where c.key = $1
		union all
		select p.key, p.parent_key, p.project_key, c.depth + 1
		from tree c join issues p on p.key = c.parent_key and ` + refs.IssueParentInProject + `
		where c.depth < ` + ParentDepthCapSQL + `
	)`

// PlanAuthorityIssues answers issue and each issue above it in its project, nearest first: the
// issues whose architects and running states nearestPlanArchitect reads while no team holds the plan
// task of issue. A write of an issue's role holders, status or labels holds the issue's owner lock, so
// a plan write that holds the owner locks of these issues reads them as they stay until it commits.
func PlanAuthorityIssues(ctx context.Context, q Queryer, issue string) ([]string, error) {
	var keys []string
	err := q.QueryRow(ctx, planAncestrySQL+` select coalesce(array_agg(key order by depth), '{}') from tree`, issue).Scan(&keys)
	return keys, err
}

var nearestPlanArchitectSQL = planAncestrySQL + `
	select holder.session, c.key from tree c cross join lateral (
		select session, daemon_proven from issue_role_session_holders
		where issue_key = c.key and role = 'architect'
		order by works_step desc, recorded_at desc, session collate "C" desc limit 1
	) holder where holder.daemon_proven and exists (
		select 1 from issues i where i.key = c.key and i.closed_at is null and i.status = any($2::text[])
			and exists (select 1 from unnest(i.labels) label where lower(label) = 'legion'))
	order by c.depth limit 1`

func nearestPlanArchitect(ctx context.Context, q Queryer, issue string) (session, of string, err error) {
	err = q.QueryRow(ctx, nearestPlanArchitectSQL, issue, model.IssueStatusesInFlight).Scan(&session, &of)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return session, of, err
}

func relayedTreeArchitect(ctx context.Context, q Queryer, issue, relayed string) (string, error) {
	architect, of, err := nearestPlanArchitect(ctx, q, issue)
	if err != nil || architect == "" {
		return "", err
	}
	if architect != relayed {
		return "", errNotPlanArchitect
	}
	if of != issue {
		var open bool
		if err := q.QueryRow(ctx, `select closed_at is null from issues where key = $1`, issue).Scan(&open); err != nil {
			return "", err
		}
		if !open {
			return "", errNotPlanArchitect
		}
	}
	return relayed, nil
}

// TaskPlanVersionSelector authorizes the version and returns the verified selector, if one is known.
// Where the caller is not the plan holder's current architect, its refusal names the changed tasks
// if the caller can read the issue.
func TaskPlanVersionSelector(ctx context.Context, q Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string, tasks []workflowstore.PlanTask) (string, error) {
	selector, refusal := taskPlanSelector(ctx, q, writer, issue, project, planAttempt, architectSession)
	if refusal != errNotPlanArchitect || tasks == nil {
		return selector, refusal
	}
	held, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return "", err
	}
	changed := held.TasksChangedBy(tasks)
	if len(changed) == 0 {
		return "", refusal
	}
	visible, err := IssuesVisibleTo(ctx, q, writer.CallerProject, []string{issue})
	if err != nil || !visible[issue] {
		return "", cmp.Or(err, refusal)
	}
	named := "task " + changed[0]
	if len(changed) > 1 {
		named = "tasks " + strings.Join(changed, ", ")
	}
	return "", Errorf(apicode.RunReportForbidden, "%s, so this version cannot change or remove %s of %s", errNotPlanArchitect.Message, named, issue)
}
