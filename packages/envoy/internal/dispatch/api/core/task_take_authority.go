package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TaskRunAuthority(ctx context.Context, q store.Queryer, issue, run string) (project, teamIssue string, err error) {
	err = q.QueryRow(ctx, `select team_project, coalesce(task->>'team_issue', '')
		from workflow_task_attempts where issue_key = $1 and id = $2`, issue, run).Scan(&project, &teamIssue)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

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

func RecordedTaskArchitect(ctx context.Context, q store.Queryer, issue string) (string, bool, error) {
	var session string
	var proven bool
	err := q.QueryRow(ctx, `select session, daemon_proven from issue_role_session_holders
		where issue_key = $1 and role = 'architect'
		order by works_step desc, recorded_at desc, session collate "C" desc limit 1`, issue).Scan(&session, &proven)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return session, proven, err
}

func CurrentTaskArchitect(ctx context.Context, q store.Queryer, issue string) (string, error) {
	session, proven, err := RecordedTaskArchitect(ctx, q, issue)
	if !proven {
		return "", err
	}
	return session, err
}

func ReadActiveTaskTeamRun(ctx context.Context, q store.Queryer, issue, project, run string) (string, error) {
	var attempt string
	err := q.QueryRow(ctx, `select a.id::text
		from issues i join workflow_task_slots slot on slot.issue_key = i.key and slot.task_key = $4
		join workflow_task_attempts a on a.issue_key = i.key and a.id = slot.attempt
		where i.key = $1 and i.project_key = $2 and a.team_project = $2 and a.team_run = $3
			and coalesce(a.task->>'team_issue', i.key) = i.key
			and i.closed_at is null and i.status = any($5::text[])
			and exists (select 1 from unnest(i.labels) label where lower(label) = 'legion')
			and a.task->'revoked_by_fold' is distinct from 'true'::jsonb
			and slot.closed_at is null and not slot.cancelled`, issue, project, run,
		workflowstore.PlanningTaskKey, model.IssueStatusesInFlight).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return attempt, err
}

func ActiveTaskTeamRun(ctx context.Context, q store.Queryer, issue, project, run string) (string, error) {
	attempt, err := ReadActiveTaskTeamRun(ctx, q, issue, project, run)
	if err != nil {
		return "", err
	}
	if attempt == "" {
		return "", Errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	architect, err := CurrentTaskArchitect(ctx, q, issue)
	if err == nil && architect == "" {
		err = Errorf(apicode.RunReportForbidden, "the taking team needs a proven current architect")
	}
	return attempt, err
}

func RequireActiveTaskIssue(ctx context.Context, q store.Queryer, issue string) error {
	var active bool
	if err := q.QueryRow(ctx, `select closed_at is null and status = any($2::text[])
		and exists (select 1 from unnest(labels) label where lower(label) = 'legion') from issues where key = $1`,
		issue, model.IssueStatusesInFlight).Scan(&active); err != nil {
		return err
	}
	if !active {
		return Errorf(apicode.RunReportForbidden, "the local team needs an active Legion issue")
	}
	architect, err := CurrentTaskArchitect(ctx, q, issue)
	if err == nil && architect == "" {
		err = Errorf(apicode.RunReportForbidden, "the taking team needs a proven current architect")
	}
	return err
}

func ReadTaskSpecCitations(ctx context.Context, q store.Queryer, document workflowstore.PlanDocument) (map[string][]text.Ref, error) {
	_, stored, err := versions.Version(ctx, q, document.ArtifactID, document.Version)
	if err != nil {
		return nil, err
	}
	_, blocks, err := docs.VersionBlocks(document.ArtifactID, stored)
	if err != nil {
		return nil, err
	}
	cited := make(map[string][]text.Ref)
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		for _, attribute := range block.Attributes {
			if attribute.Name != "serves" {
				continue
			}
			pointers, err := pmdoc.ParseTypedBlockPointerValue(block.Type, attribute.Name, attribute.Value)
			if err != nil {
				return nil, err
			}
			for _, pointer := range pointers {
				if _, node := pmdoc.RequirementNodeID(pointer); node {
					continue
				}
				ref, ok := text.CanonicalBlockRef(pointer)
				if !ok {
					return nil, fmt.Errorf("task %s of the selected plan names a requirement that is no block reference", block.ID)
				}
				cited[block.ID] = append(cited[block.ID], ref)
			}
		}
	}
	return cited, nil
}

type TaskApprovalBasis struct {
	Version  int  `json:"-" dispatch:"private"`
	Approved bool `json:"-" dispatch:"private"`
}

func ReadTaskApprovalBasis(ctx context.Context, q store.Queryer, artifact string) (TaskApprovalBasis, error) {
	var basis TaskApprovalBasis
	// A review of an unrequested draft can supersede a review only on that same version.
	err := q.QueryRow(ctx, `with authorized as (
		select id, version, state, ask_id, event_seq, created_at from artifact_reviews
		where artifact_id = $1 and `+docs.DesignReviewAuthoritySQL+`
	)
	select version, state = 'approved' from authorized artifact_reviews
	where version in (
		select review.version from authorized review
		where review.state = 'approved' or exists (
			select 1 from `+askrows.Unchecked(askrows.ID, askrows.Approval)+` a, jsonb_array_elements(a.approval->'documents') d
			where a.id = review.ask_id and d->>'artifact_id' = $1::uuid::text
				and d->>'requested_version' = review.version::text
		)
	)
	order by version desc, `+docs.ReviewOrder+` limit 1`, artifact).Scan(&basis.Version, &basis.Approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskApprovalBasis{}, nil
	}
	return basis, err
}

func ReadExactTaskApprovalBasis(ctx context.Context, q store.Queryer, artifact string, version int) (TaskApprovalBasis, error) {
	var basis TaskApprovalBasis
	err := q.QueryRow(ctx, `select version, state = 'approved' from artifact_reviews
		where artifact_id = $1 and version = $2::bigint and `+docs.DesignReviewAuthoritySQL+`
		order by `+docs.ReviewOrder+` limit 1`, artifact, version).Scan(&basis.Version, &basis.Approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskApprovalBasis{}, nil
	}
	return basis, err
}

func TaskApprovalReviewChanged(ctx context.Context, tx pgx.Tx, artifact string, version int, state string, requested bool) error {
	basis, err := ReadTaskApprovalBasis(ctx, tx, artifact)
	if err != nil {
		return err
	}
	approved := state == "approved"
	if version == basis.Version && basis.Approved == approved {
		return nil
	}
	standing := version == basis.Version || version > basis.Version && (approved || requested)
	if version > basis.Version && !standing {
		return nil
	}
	return AdvanceTaskApprovalBasis(ctx, tx, artifact, TaskApprovalReadinessChange{
		Standing: standing, version: version, approved: approved,
	})
}

// TaskApprovalReviewsWithdrawn marks for a new read the task readiness that the reviews written by the
// answer given at answeredAt to the approval request askID decided, with the approvals Dispatch carried
// forward from them. It reads them before the take-back's event lands, as TaskApprovalReviewChanged
// reads before its review lands, so each still stands.
func TaskApprovalReviewsWithdrawn(ctx context.Context, tx pgx.Tx, askID string, answeredAt time.Time) error {
	rows, err := tx.Query(ctx, `select r.artifact_id::text, r.version, r.state from artifact_reviews r
		where r.ask_id = $1::uuid and r.created_at = $2
		union
		select carry.artifact_id::text, carry.version, carry.state from artifact_reviews r
		join artifact_reviews carry on carry.artifact_id = r.artifact_id and carry.carries_version = r.version
			and carry.kind = r.kind and carry.actor->>'kind' = r.actor->>'kind' and carry.actor->>'id' = r.actor->>'id'
			and carry.created_at >= r.created_at and carry.id <> r.id
		where r.ask_id = $1::uuid and r.created_at = $2 and r.carries_version is null and r.state = 'approved'
		order by 1, 2`, askID, answeredAt)
	if err != nil {
		return err
	}
	type withdrawn struct {
		artifact string
		version  int
		state    string
	}
	reviews, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (withdrawn, error) {
		var review withdrawn
		err := row.Scan(&review.artifact, &review.version, &review.state)
		return review, err
	})
	if err != nil {
		return err
	}
	for _, review := range reviews {
		if err := AdvanceTaskApprovalBasis(ctx, tx, review.artifact, TaskApprovalReadinessChange{
			Standing: true, version: review.version, approved: review.state != "approved",
		}); err != nil {
			return err
		}
	}
	return nil
}

type TaskApprovalReadinessChange struct {
	Standing bool `json:"-" dispatch:"private"`
	version  int
	approved bool
}

func AdvanceTaskApprovalBasis(ctx context.Context, tx pgx.Tx, artifact string, change TaskApprovalReadinessChange) error {
	var issue, refKey string
	err := tx.QueryRow(ctx, `select coalesce(issue_key, ''), coalesce(ref_key, '') from artifacts where id = $1 and kind = 'doc'`,
		artifact).Scan(&issue, &refKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || issue == "" {
		return err
	}
	plan, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil || !plan.TaskForm() {
		return err
	}
	configured, err := workflowstore.ConfiguredTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return err
	}
	published, available, err := tryTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return err
	}
	// Keep the approval write independent of the gate-list read while fencing old readiness when its scope is unknown.
	maps.Copy(configured, published)
	if change.Standing {
		if !available {
			_, err := workflowstore.TaskDesignReadinessChanged(ctx, tx, issue)
			return err
		}
		for _, id := range configured {
			if id == artifact {
				_, err := workflowstore.TaskDesignReadinessChanged(ctx, tx, issue)
				return err
			}
		}
	}
	if _, specRequired := configured[model.GatedStepSpec]; plan.Document == nil || available && !specRequired {
		return nil
	}
	return advanceCitedTaskApprovalBasis(ctx, tx, plan, artifact, refKey, change)
}

func advanceCitedTaskApprovalBasis(ctx context.Context, tx pgx.Tx, plan *workflowstore.Plan, artifact, refKey string, change TaskApprovalReadinessChange) error {
	citations, err := ReadTaskSpecCitations(ctx, tx, *plan.Document)
	if err != nil {
		return err
	}
	var affected []string
	var readExact, exactChanged bool
	for _, task := range plan.Tasks {
		if !task.RequiresSourceApproval() {
			continue
		}
		for _, ref := range citations[task.ID] {
			if ref.IssueKey != plan.Issue || ref.IssueKey+"/"+ref.ID != refKey {
				continue
			}
			matchesPin := change.version > 0 && ref.Pin == change.version
			if matchesPin && !readExact {
				basis, err := ReadExactTaskApprovalBasis(ctx, tx, artifact, change.version)
				if err != nil {
					return err
				}
				readExact, exactChanged = true, basis.Approved != change.approved
			}
			if ref.Pin == 0 && change.Standing || matchesPin && exactChanged {
				affected = append(affected, task.ID)
				break
			}
		}
	}
	return workflowstore.TaskReadinessChanged(ctx, tx, plan, affected)
}

func tryTaskApprovalDocuments(ctx context.Context, tx pgx.Tx, issue string) (map[string]string, bool, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	var documents map[string]string
	if _, err = probe.Exec(ctx, `lock table design_gates in access share mode nowait`); err == nil {
		err = probe.QueryRow(ctx, `select coalesce(jsonb_object_agg(step, artifact_id), '{}'::jsonb)
			from design_gates where issue = $1 and step = any($2::text[]) and holds is distinct from false`,
			issue, model.GatedStepsKnown).Scan(&documents)
	}
	if rollbackErr := probe.Rollback(ctx); rollbackErr != nil {
		return nil, false, errors.Join(err, rollbackErr)
	}
	return documents, err == nil, nil
}

type TaskPlanHolder struct {
	Attempt         string
	TeamIssue       string
	TeamProject     string
	TeamRun         string
	TeamPlanAttempt string
	Current         bool
	Recorded        bool
}

func ReadTaskPlanHolder(ctx context.Context, q store.Queryer, issue string) (TaskPlanHolder, error) {
	var held TaskPlanHolder
	err := q.QueryRow(ctx, `select coalesce(a.id::text, ''), coalesce(a.task->>'team_issue', s.issue_key),
		coalesce(a.team_project, ''), coalesce(a.team_run::text, ''), coalesce(a.task->>'team_plan_attempt', ''),
		(s.closed_at is null and not s.cancelled and a.id is not null and a.task->'revoked_by_fold' is distinct from 'true'::jsonb)
		from workflow_task_slots s left join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
		where s.issue_key = $1 and s.task_key = $2`, issue, workflowstore.PlanningTaskKey).
		Scan(&held.Attempt, &held.TeamIssue, &held.TeamProject, &held.TeamRun, &held.TeamPlanAttempt, &held.Current)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskPlanHolder{}, nil
	}
	held.Recorded = err == nil
	return held, err
}

func TaskPlanHasCustody(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	held, err := ReadTaskPlanHolder(ctx, q, issue)
	return held.Recorded, err
}

func RequireTaskPlanSelection(ctx context.Context, q Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string) error {
	if err := TaskSourceScope(ctx, q, writer, issue); err != nil {
		return err
	}
	held, err := ReadTaskPlanHolder(ctx, q, issue)
	if err != nil {
		return err
	}
	if !held.Recorded {
		if planAttempt == "" && writer.ProvesProjectDaemon(project) {
			return nil
		}
		return Errorf(apicode.RunReportForbidden, "take the issue's plan task before writing its plan")
	}
	if !held.Current || planAttempt != "" && planAttempt != held.Attempt {
		return ErrReportStale
	}
	if held.TeamIssue != issue {
		attempt, err := ActiveTaskTeamRun(ctx, q, held.TeamIssue, held.TeamProject, held.TeamRun)
		if err != nil {
			return err
		}
		if attempt != held.TeamPlanAttempt {
			return ErrReportStale
		}
	} else if err := RequireActiveTaskIssue(ctx, q, issue); err != nil {
		return err
	}
	architect, err := CurrentTaskArchitect(ctx, q, held.TeamIssue)
	if err != nil {
		return err
	}
	if architect == "" {
		return Errorf(apicode.RunReportForbidden, "the plan holder needs its proven current architect")
	}
	if planAttempt != "" && architectSession == architect && writer.ProvesProjectDaemon(held.TeamProject) {
		return nil
	}
	if writer.Caller.ID == architect && writer.Caller.Proven && CredentialProvesSession(writer.Caller) &&
		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject.Is(held.TeamProject) {
		return nil
	}
	return errNotPlanArchitect
}

var errNotPlanArchitect = Errorf(apicode.RunReportForbidden, "only the plan holder's current architect can write the plan")

// RequireTaskPlanVersion is RequireTaskPlanSelection for the version tasks. Where the caller is not
// the plan holder's current architect, its refusal also names each task of the selected plan that the
// version changes or removes, if the caller can read the issue. Nil tasks, a write that is no plan of
// tasks, names none.
func RequireTaskPlanVersion(ctx context.Context, q Queryer, writer IssueWriter, issue, project, planAttempt, architectSession string, tasks []workflowstore.PlanTask) error {
	refusal := RequireTaskPlanSelection(ctx, q, writer, issue, project, planAttempt, architectSession)
	if refusal != errNotPlanArchitect || tasks == nil {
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
	return Errorf(apicode.RunReportForbidden, "%s, so this version cannot change or remove %s of %s", errNotPlanArchitect.Message, named, issue)
}
