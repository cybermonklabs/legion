package legionkit

import (
	"context"
	"errors"

	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TaskDependencyContext(ctx context.Context, callerProject string) context.Context {
	seen := core.ReferenceSeen(ctx)
	return workflowstore.WithDependencyVisibility(ctx, func(project string, private bool) bool {
		return seen(project) && (!private || callerProject == "" || callerProject == project)
	})
}

func PublishedTaskApprovalDocuments(gates []core.IssueDesignGate) map[string]string {
	documents := make(map[string]string, len(gates))
	for _, gate := range gates {
		if gate.Holds == nil || *gate.Holds {
			documents[gate.Step] = gate.ArtifactID
		}
	}
	return documents
}

func TaskApprovalGateScopeChanged(ctx context.Context, q store.Queryer, issue string, before, after []core.IssueDesignGate) (bool, error) {
	previous, current := PublishedTaskApprovalDocuments(before), PublishedTaskApprovalDocuments(after)
	if maps.Equal(previous, current) {
		return false, nil
	}
	configured, err := core.ConfiguredTaskApprovalDocuments(ctx, q, issue)
	if err != nil {
		return false, err
	}
	effectiveBefore := maps.Clone(configured)
	maps.Copy(effectiveBefore, previous)
	maps.Copy(configured, current)
	return !maps.Equal(effectiveBefore, configured), nil
}

// RunsTaskWorkflow reports whether issue runs by tasks with attempts: its plan task holds custody,
// or its newest plan defines such tasks.
func RunsTaskWorkflow(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	if held, err := core.TaskPlanHasCustody(ctx, q, issue); err != nil || held {
		return held, err
	}
	selected, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return false, err
	}
	return selected.TaskForm(), nil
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
	current, err := core.ActiveTaskTeamRun(ctx, q, issue, attempt.TeamProject, attempt.TeamRun)
	var refusal *apicode.Refused
	if errors.As(err, &refusal) || err == nil && current != expected {
		return core.ErrReportStale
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
	approved     map[taskApprovalDocument]core.TaskApprovalBasis
	requirements map[taskApprovalDocument]map[string]bool
}

func readTaskSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) (*taskSourceApproval, error) {
	issue := workflow.Issue
	record, err := ReadDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	gates, err := core.ConfiguredTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	maps.Copy(gates, PublishedTaskApprovalDocuments(record.Gates))
	source := &taskSourceApproval{
		issue: issue, gates: gates,
		artifacts:    make(map[string]string),
		approved:     make(map[taskApprovalDocument]core.TaskApprovalBasis),
		requirements: make(map[taskApprovalDocument]map[string]bool),
	}
	if _, required := gates[model.GatedStepSpec]; required && workflow.Plan != nil && workflow.Plan.Document != nil {
		source.cited, err = core.ReadTaskSpecCitations(ctx, tx, *workflow.Plan.Document)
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
			return core.Errorf(apicode.RunReportConflict, "the original source still needs its %s approval", step)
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

func (source *taskSourceApproval) documentApproval(ctx context.Context, tx pgx.Tx, artifact string, pin int) (core.TaskApprovalBasis, error) {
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

func sourceTaskDocumentApproval(ctx context.Context, tx pgx.Tx, issue, artifact string, pin int) (core.TaskApprovalBasis, error) {
	var eligible bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifacts a where a.issue_key = $1
		and a.id::text = $2 and a.kind = 'doc'
		and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`,
		issue, artifact).Scan(&eligible); err != nil || !eligible {
		return core.TaskApprovalBasis{}, err
	}
	if pin > 0 {
		return core.ReadExactTaskApprovalBasis(ctx, tx, artifact, pin)
	}
	basis, err := core.ReadTaskApprovalBasis(ctx, tx, artifact)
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
