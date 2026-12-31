package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type PlanRecordInput struct {
	Actor               *model.Actor                     `json:"actor"`
	Generation          *int64                           `json:"generation" required:"true"`
	Source              *string                          `json:"source" enum:"default,owner" required:"true"`
	ArtifactID          *string                          `json:"artifact_id"`
	Version             *int                             `json:"version"`
	PreviousVersion     *int                             `json:"previous_version,omitempty"`
	Tasks               []planTaskInput                  `json:"tasks" required:"true"`
	Archives            []workflowstore.TaskArchive      `json:"archives,omitempty"`
	PlanGroup           string                           `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	ProductionCheckRole *string                          `json:"production_check_role,omitempty"`
	Cancellations       []PlanTaskCancellation           `json:"cancellations,omitempty"`
	Transfers           []workflowstore.PlanTaskTransfer `json:"transfers,omitempty"`
	PlanAttempt         string                           `json:"plan_attempt,omitempty"`
	ArchitectSession    string                           `json:"architect_session,omitempty"`
}

type planTaskInput struct {
	ID          string                `json:"id" required:"true"`
	BlockID     string                `json:"block_id,omitempty"`
	Steps       []string              `json:"steps,omitempty"`
	Needs       *[]string             `json:"needs"`
	Attesters   *[]model.PlanAttester `json:"attesters"`
	Role        string                `json:"role,omitempty"`
	Type        string                `json:"type,omitempty"`
	Agent       string                `json:"agent,omitempty"`
	Model       string                `json:"model,omitempty"`
	Attests     []string              `json:"attests,omitempty"`
	Workspace   *string               `json:"workspace,omitempty" enum:"issue,worktree,pod"`
	Merges      *bool                 `json:"merges,omitempty"`
	Repository  string                `json:"repository,omitempty"`
	PullRequest int                   `json:"pull_request,omitempty"`
	ChildIssue  string                `json:"child_issue,omitempty"`
	FixesDefect string                `json:"fixes_defect,omitempty" format:"uuid"`
}

type PlanTaskCancellation struct {
	Task   string `json:"task" required:"true"`
	Reason string `json:"reason" required:"true"`
}

func (task planTaskInput) definition() workflowstore.PlanTask {
	return workflowstore.PlanTask{
		ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
		Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
		Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
		ChildIssue: task.ChildIssue, FixesDefect: task.FixesDefect,
	}
}

func planTaskInputOf(task workflowstore.PlanTask) planTaskInput {
	return planTaskInput{
		ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
		Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
		Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
		ChildIssue: task.ChildIssue, FixesDefect: task.FixesDefect,
	}
}

type AdmittedPlanBodyKey struct{}

func (s *Server) gateIssuePlan(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		var input PlanRecordInput
		if route.Decoded() {
			input = V2Body[PlanRecordInput](r)
		} else {
			if refusal := JsonContentTypeRefusal(r); refusal != nil {
				s.WriteHandlerError(w, r, refusal)
				return
			}
			data, err := ReadBounded(r, route.BodyLimit)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			body, err := ReadJSONBody(r, &input, route.BodyLimit.Bytes, BodyLimitRefusal(route.BodyLimit))
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			LogUndeclaredMembers(r, &input, body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			r = r.WithContext(context.WithValue(r.Context(), AdmittedPlanBodyKey{}, input))
		}
		key := r.PathValue("key")
		if textEdit, taskForm := input.PlanForm(input.StoreTasks()); textEdit || taskForm {
			if err := s.admitTaskPlanWriter(r, key, input); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		} else {
			actor, _, err := s.ResolveRecordedActor(r, caller, human, input.Actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !s.isIssueDaemon(r, actor, key) {
				s.RefuseCaller(w, r, route.Caller)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) admitTaskPlanWriter(r *http.Request, key string, input PlanRecordInput) error {
	writer, _, err := s.ResolveRequestWriter(r, input.Actor)
	if err != nil {
		return err
	}
	project := LegionProjectOf(key)
	if writer.ProvesProjectDaemon(project) {
		return nil
	}
	held, err := ReadTaskPlanHolder(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		return err
	}
	if !held.Recorded {
		return Errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
	}
	return RequireTaskPlanSelection(r.Context(), s.Deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession)
}

func (input PlanRecordInput) StoreTasks() []workflowstore.PlanTask {
	if input.Tasks == nil {
		return nil
	}
	tasks := make([]workflowstore.PlanTask, len(input.Tasks))
	for i, task := range input.Tasks {
		tasks[i] = task.definition()
	}
	return tasks
}

func (input PlanRecordInput) HasDisposition() bool {
	return len(input.Cancellations) != 0 || len(input.Transfers) != 0
}

// PlanForm classifies a plan write the same way for the route's caller gate and for the handler.
// A text edit names previous_version. A task plan defines a task with a task-form field, or names
// only dispositions with an empty task list. Any other write is a positional plan.
func (input PlanRecordInput) PlanForm(tasks []workflowstore.PlanTask) (textEdit, taskForm bool) {
	switch {
	case input.PreviousVersion != nil:
		return true, false
	case len(tasks) == 0:
		return false, tasks != nil && input.HasDisposition()
	}
	return false, workflowstore.IsTaskPlan(tasks)
}

func (input PlanRecordInput) MatchesLegacyPlan(held workflowstore.Plan) bool {
	if input.Generation == nil || input.Source == nil {
		return false
	}
	var document workflowstore.PlanDocument
	if held.Document != nil {
		document = *held.Document
	}
	return input.Document() == document && apiform.ChangesNothing(input, PlanHeld(input, held), apiform.NoSetterRecorded, "")
}

func (input PlanRecordInput) Document() workflowstore.PlanDocument {
	var document workflowstore.PlanDocument
	if input.ArtifactID != nil {
		document.ArtifactID = *input.ArtifactID
	}
	if input.Version != nil {
		document.Version = *input.Version
	}
	return document
}

func RedactVisiblePlanReferences(ctx context.Context, q store.Queryer, tasks []*workflowstore.PlanTask) (bool, error) {
	var issues []string
	for _, task := range tasks {
		issues = task.AppendReferenceIssues(issues)
	}
	if len(issues) == 0 {
		return false, nil
	}
	seen, err := SeenIssueKeys(ctx, q, issues)
	if err != nil {
		return false, err
	}
	if len(seen) == len(issues) {
		return false, nil
	}
	visible := make(map[string]bool, len(seen))
	for _, issue := range seen {
		visible[issue] = true
	}
	sees := func(issue string) bool { return visible[issue] }
	changed := false
	for _, task := range tasks {
		changed = task.FilterReferenceIssues(sees) || changed
	}
	return changed, nil
}

// ProjectKeptPlan is a kept answer that is a plan, less the references to an issue that the request's viewer cannot see,
// and less each dependency input whose evidence such an issue recorded, as the task workflow's read leaves them out.
func ProjectKeptPlan(ctx context.Context, q store.Queryer, body []byte) ([]byte, error) {
	plan, err := decodeStoredPlan(body)
	if err != nil {
		return nil, fmt.Errorf("decode a kept plan: %w", err)
	}
	tasks := plan.references()
	owners, err := workflowstore.DependencyEvidenceIssues(ctx, q, tasks)
	if err != nil {
		return nil, err
	}
	var issues []string
	for _, task := range tasks {
		issues = task.AppendReferenceIssues(issues)
	}
	seen, err := SeenIssues(ctx, q, slices.AppendSeq(issues, maps.Values(owners)))
	if err != nil {
		return nil, err
	}
	sees := func(issue string) bool { return seen[issue] }
	changed := false
	for _, task := range tasks {
		changed = task.FilterReferenceIssues(sees) || changed
		changed = task.FilterDependencyEvidence(owners, sees) || changed
	}
	if !changed {
		return body, nil
	}
	return plan.projected()
}

// RedactVisiblePlanVersions takes out of each version, in place, the references to an issue that the
// request's viewer cannot see.
func RedactVisiblePlanVersions(ctx context.Context, q store.Queryer, versions []workflowstore.MadePlan) error {
	var tasks []*workflowstore.PlanTask
	for i := range versions {
		for j := range versions[i].Plan.Tasks {
			tasks = append(tasks, &versions[i].Plan.Tasks[j])
		}
	}
	_, err := RedactVisiblePlanReferences(ctx, q, tasks)
	return err
}

func PlanRecord(plan workflowstore.Plan) model.PlanRecord {
	record := model.PlanRecord{
		ID: plan.ID, Issue: plan.Issue, Generation: plan.Generation, Source: plan.Source, PlanGroup: plan.Group,
		ProductionCheckRole: plan.ProductionCheckRole,
		TextEditBaseVersion: plan.TextEditBaseVersion,
		Tasks:               make([]model.PlanTask, len(plan.Tasks)),
	}
	if plan.Document != nil {
		document := *plan.Document
		record.ArtifactID, record.Version = &document.ArtifactID, &document.Version
	}
	for index, task := range plan.Tasks {
		record.Tasks[index] = model.PlanTask{
			ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
			Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
			Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
			ChildIssue: task.ChildIssue, QualifiedNeeds: task.QualifiedNeeds, DependencyInputs: task.DependencyInputs,
			FixesDefect: task.FixesDefect, Text: task.Text, Guidance: task.Guidance, RolePrompt: task.RolePrompt,
		}
	}
	return record
}
