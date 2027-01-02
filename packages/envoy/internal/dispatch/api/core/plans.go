package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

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
		if allowed, err := architectSelectsUntakenPlan(r.Context(), s.Deps.Store.Pool, writer, key, project); allowed || err != nil {
			return err
		}
		return Errorf(apicode.StepWriter, "the issue's proven daemon, or its nearest current architect, selects its task plan")
	}
	return RequireTaskPlanSelection(r.Context(), s.Deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession)
}

// RedactVisiblePlanReferences takes out of tasks, each a reader's copy, every reference to an issue that the request's
// viewer cannot see, and says whether it took anything out.
func RedactVisiblePlanReferences(ctx context.Context, q store.Queryer, tasks []*workflowstore.PlanTask) (bool, error) {
	return workflowstore.FilterHiddenReferences(tasks, nil, seenIssuesFor(ctx, q))
}

func seenIssuesFor(ctx context.Context, q store.Queryer) func([]string) (func(string) bool, error) {
	return func(issues []string) (func(string) bool, error) {
		seen, err := SeenIssues(ctx, q, issues)
		return func(issue string) bool { return seen[issue] }, err
	}
}

// ProjectKeptPlan is a kept answer that is a plan, less the references to an issue that the request's viewer cannot
// see, and less each dependency input whose evidence such an issue recorded, as the task workflow's read leaves them
// out.
func ProjectKeptPlan(ctx context.Context, q store.Queryer, body []byte) ([]byte, error) {
	plan, err := decodeStoredPlan(body)
	if err != nil {
		return nil, fmt.Errorf("decode a kept plan: %w", err)
	}
	tasks := plan.References()
	owners, err := workflowstore.DependencyEvidenceIssues(ctx, q, tasks)
	if err != nil {
		return nil, err
	}
	if changed, err := workflowstore.FilterHiddenReferences(tasks, owners, seenIssuesFor(ctx, q)); err != nil || !changed {
		return body, err
	}
	return plan.Projected()
}

func PlanRecord(plan workflowstore.Plan) model.PlanRecord {
	record := model.PlanRecord{
		ID: plan.ID, Issue: plan.Issue, Generation: plan.Generation, Source: plan.Source, PlanGroup: plan.Group,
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
