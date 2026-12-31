package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TaskDependencyContext(ctx context.Context, callerProject string) context.Context {
	seen := ReferenceSeen(ctx)
	return workflowstore.WithDependencyVisibility(ctx, func(project string, private bool) bool {
		return seen(project) && (!private || callerProject == "" || callerProject == project)
	})
}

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
	if private && writer.CallerProject != "" && writer.CallerProject != project {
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
			pointers, err := pmdoc.ParseBlockPointerValue(attribute.Value)
			if err != nil {
				return nil, err
			}
			for _, pointer := range pointers {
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

func PublishedTaskApprovalDocuments(gates []IssueDesignGate) map[string]string {
	documents := make(map[string]string, len(gates))
	for _, gate := range gates {
		if gate.Holds == nil || *gate.Holds {
			documents[gate.Step] = gate.ArtifactID
		}
	}
	return documents
}

func taskApprovalGateScopeChanged(ctx context.Context, q store.Queryer, issue string, before, after []IssueDesignGate) (bool, error) {
	previous, current := PublishedTaskApprovalDocuments(before), PublishedTaskApprovalDocuments(after)
	if maps.Equal(previous, current) {
		return false, nil
	}
	configured, err := ConfiguredTaskApprovalDocuments(ctx, q, issue)
	if err != nil {
		return false, err
	}
	effectiveBefore := maps.Clone(configured)
	maps.Copy(effectiveBefore, previous)
	maps.Copy(configured, current)
	return !maps.Equal(effectiveBefore, configured), nil
}

func ConfiguredTaskApprovalDocuments(ctx context.Context, q store.Queryer, issue string) (map[string]string, error) {
	rows, err := q.Query(ctx, inboxsql.GateArtifactsTerms+`
		select required.step, coalesce((select d.id::text from gate_artifacts d where d.key = i.key
			and case when required.step = $2 then d.is_primary else d.is_verification end
			order by d.id limit 1), '')
		from gate_issues i, unnest(i.steps) required(step)`, []string{issue}, model.GatedStepSpec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gates := make(map[string]string)
	for rows.Next() {
		var step, artifact string
		if err := rows.Scan(&step, &artifact); err != nil {
			return nil, err
		}
		gates[step] = artifact
	}
	return gates, rows.Err()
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
	configured, err := ConfiguredTaskApprovalDocuments(ctx, tx, issue)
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
			return workflowstore.TaskDesignReadinessChanged(ctx, tx, issue)
		}
		for _, id := range configured {
			if id == artifact {
				return workflowstore.TaskDesignReadinessChanged(ctx, tx, issue)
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

// RunsTaskWorkflow reports whether issue runs by tasks with attempts: its plan task holds custody,
// or its newest plan defines such tasks.
func RunsTaskWorkflow(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	if held, err := TaskPlanHasCustody(ctx, q, issue); err != nil || held {
		return held, err
	}
	selected, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return false, err
	}
	return selected.TaskForm(), nil
}

func requireTaskPlanWrite(ctx context.Context, q Queryer, writer IssueWriter, issue, project, planAttempt string) error {
	return RequireTaskPlanSelection(ctx, q, writer, issue, project, planAttempt, "")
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
		writer.Credential != nil && writer.Credential.Session == architect && writer.CallerProject == held.TeamProject {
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

func TaskTakeOwners(issue, teamIssue string) []store.Owner {
	owners := []store.Owner{store.IssueOwner(issue)}
	if teamIssue != "" && teamIssue != issue {
		owners = append(owners, store.IssueOwner(teamIssue))
	}
	return owners
}

func TaskSourceRepository(workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask) string {
	if task.Repository != "" {
		return task.Repository
	}
	if workflow.Repository != nil {
		return *workflow.Repository
	}
	return ""
}

func taskAttemptTeamCurrent(ctx context.Context, q store.Queryer, source string, attempt *workflowstore.TaskAttempt) error {
	issue, expected := attempt.TeamIssue, attempt.Authority.TeamPlanAttempt
	if issue == "" && attempt.TaskKey == workflowstore.PlanningTaskKey {
		issue, expected = source, attempt.ID
	}
	if issue == "" {
		return nil
	}
	current, err := ActiveTaskTeamRun(ctx, q, issue, attempt.TeamProject, attempt.TeamRun)
	var refusal *apicode.Refused
	if errors.As(err, &refusal) || err == nil && current != expected {
		return ErrReportStale
	}
	return err
}

func applyTaskApprovalReadiness(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) error {
	var source *taskSourceApproval
	for i := range workflow.Tasks {
		slot := &workflow.Tasks[i]
		task := workflow.PlanTask(slot.ID)
		attempt := workflow.Attempt(slot.Attempt)
		launchNeedsApproval := slot.LaunchReady && attempt != nil && workflowstore.PlanTask(attempt.Definition).RequiresSourceApproval() &&
			!HasBoundTaskSession(attempt, 0)
		if !launchNeedsApproval && (!slot.Ready || task == nil || !task.RequiresSourceApproval()) {
			continue
		}
		if source == nil {
			var err error
			source, err = readTaskSourceApproval(ctx, tx, workflow)
			if err != nil {
				return err
			}
		}
		if err := source.require(ctx, tx, slot.ID); err != nil {
			var refusal *apicode.Refused
			if !errors.As(err, &refusal) {
				return err
			}
			if task != nil && task.RequiresSourceApproval() {
				slot.Ready = false
			}
			if launchNeedsApproval {
				slot.LaunchReady = false
			}
		}
	}
	return nil
}

func RequireTaskSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask) error {
	if !task.RequiresSourceApproval() {
		return nil
	}
	source, err := readTaskSourceApproval(ctx, tx, workflow)
	if err != nil {
		return err
	}
	return source.require(ctx, tx, task.ID)
}

func HasBoundTaskSession(attempt *workflowstore.TaskAttempt, number int64) bool {
	latest := attempt.LatestLaunch()
	return latest != nil && !latest.Retired && latest.Session != "" && (number == 0 || latest.Number == number)
}

type taskApprovalDocument struct {
	artifact string
	version  int
}

type taskSourceApproval struct {
	issue        string
	gates        map[string]string
	cited        map[string][]text.Ref
	artifacts    map[string]string
	approved     map[taskApprovalDocument]TaskApprovalBasis
	requirements map[taskApprovalDocument]map[string]bool
}

func readTaskSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) (*taskSourceApproval, error) {
	issue := workflow.Issue
	record, err := ReadDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	gates, err := ConfiguredTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	maps.Copy(gates, PublishedTaskApprovalDocuments(record.Gates))
	source := &taskSourceApproval{
		issue: issue, gates: gates,
		artifacts:    make(map[string]string),
		approved:     make(map[taskApprovalDocument]TaskApprovalBasis),
		requirements: make(map[taskApprovalDocument]map[string]bool),
	}
	if _, required := gates[model.GatedStepSpec]; required && workflow.Plan != nil && workflow.Plan.Document != nil {
		source.cited, err = ReadTaskSpecCitations(ctx, tx, *workflow.Plan.Document)
	}
	return source, err
}

func (source *taskSourceApproval) require(ctx context.Context, tx pgx.Tx, task string) error {
	for _, step := range model.GatedStepsKnown {
		artifact, required := source.gates[step]
		if !required {
			continue
		}
		var citations []text.Ref
		if step == model.GatedStepSpec {
			citations = source.cited[task]
		}
		approved, err := source.documentApproved(ctx, tx, artifact, citations)
		if err != nil {
			return err
		}
		if !approved {
			return Errorf(apicode.RunReportConflict, "the original source still needs its %s approval", step)
		}
	}
	return nil
}

func (source *taskSourceApproval) documentApproved(ctx context.Context, tx pgx.Tx, artifact string, citations []text.Ref) (bool, error) {
	citesGate := false
	for _, ref := range citations {
		if ref.IssueKey != source.issue {
			return false, nil
		}
		named, err := source.citedArtifact(ctx, tx, ref.ID)
		if err != nil || named == "" {
			return false, err
		}
		citesGate = citesGate || named == artifact
		basis, err := source.documentApproval(ctx, tx, named, ref.Pin)
		if err != nil || !basis.Approved {
			return false, err
		}
		terms, err := source.approvedRequirements(ctx, tx, taskApprovalDocument{artifact: named, version: basis.Version})
		if err != nil || !terms[ref.Block] {
			return false, err
		}
	}
	if citesGate {
		return true, nil
	}
	basis, err := source.documentApproval(ctx, tx, artifact, 0)
	return basis.Approved, err
}

func (source *taskSourceApproval) citedArtifact(ctx context.Context, q store.Queryer, slug string) (string, error) {
	if id, read := source.artifacts[slug]; read {
		return id, nil
	}
	var id string
	err := q.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and ref_key = $2`,
		source.issue, source.issue+"/"+slug).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	source.artifacts[slug] = id
	return id, nil
}

func (source *taskSourceApproval) documentApproval(ctx context.Context, tx pgx.Tx, artifact string, pin int) (TaskApprovalBasis, error) {
	document := taskApprovalDocument{artifact: artifact, version: pin}
	if basis, read := source.approved[document]; read {
		return basis, nil
	}
	basis, err := sourceTaskDocumentApproval(ctx, tx, source.issue, artifact, pin)
	if err == nil {
		source.approved[document] = basis
	}
	return basis, err
}

func (source *taskSourceApproval) approvedRequirements(ctx context.Context, q store.Queryer, document taskApprovalDocument) (map[string]bool, error) {
	if terms, read := source.requirements[document]; read {
		return terms, nil
	}
	_, stored, err := versions.Version(ctx, q, document.artifact, document.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, blocks, err := docs.VersionBlocks(document.artifact, stored)
	if err != nil {
		return nil, err
	}
	terms := make(map[string]bool)
	for _, block := range blocks {
		if block.Type == "requirement" {
			terms[block.ID] = true
		}
	}
	source.requirements[document] = terms
	return terms, nil
}

func sourceTaskDocumentApproval(ctx context.Context, tx pgx.Tx, issue, artifact string, pin int) (TaskApprovalBasis, error) {
	var eligible bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifacts a where a.issue_key = $1
		and a.id::text = $2 and a.kind = 'doc'
		and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`,
		issue, artifact).Scan(&eligible); err != nil || !eligible {
		return TaskApprovalBasis{}, err
	}
	if pin > 0 {
		return ReadExactTaskApprovalBasis(ctx, tx, artifact, pin)
	}
	basis, err := ReadTaskApprovalBasis(ctx, tx, artifact)
	if err != nil || !basis.Approved {
		return basis, err
	}
	request, err := asks.OpenRequestUnchecked(ctx, tx, artifact)
	if err != nil || request == nil {
		return basis, err
	}
	document := request.Approval.Document(artifact)
	basis.Approved = document == nil || document.RequestedVersion <= basis.Version
	return basis, nil
}
