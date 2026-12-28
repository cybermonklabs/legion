package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type planRecordInput struct {
	Actor      *model.Actor                `json:"actor"`
	Generation *int64                      `json:"generation" required:"true"`
	Source     *string                     `json:"source" enum:"default,owner" required:"true"`
	ArtifactID *string                     `json:"artifact_id"`
	Version    *int                        `json:"version"`
	Tasks      []planTaskInput             `json:"tasks" required:"true"`
	Archives   []workflowstore.TaskArchive `json:"archives,omitempty"`
	PlanGroup  string                      `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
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
}

type admittedPlanBodyKey struct{}

func (s *server) gateIssuePlan(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		var input planRecordInput
		if route.decoded() {
			input = v2Body[planRecordInput](r)
		} else {
			if refusal := jsonContentTypeRefusal(r); refusal != nil {
				s.writeHandlerError(w, r, refusal)
				return
			}
			data, err := readBounded(r, route.BodyLimit)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			body, err := readJSONBody(r, &input, route.BodyLimit.Bytes, route.BodyLimit.TooLarge)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			logUndeclaredMembers(r, &input, body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			r = r.WithContext(context.WithValue(r.Context(), admittedPlanBodyKey{}, input))
		}
		key := r.PathValue("key")
		if workflowstore.IsTaskPlan(input.storeTasks()) {
			writer, err := s.requestWriter(r, input.Actor)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !writer.provesProjectDaemon(legionProjectOf(key)) {
				writeError(w, r, apicode.StepWriter, "the issue's proven daemon selects its task plan")
				return
			}
		} else {
			actor, err := recordedActor(r, caller, human, input.Actor)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !s.isIssueDaemon(r, actor, key) {
				s.refuseCaller(w, r, route.Caller)
				return
			}
		}
		next(w, r)
	}
}

func (s *server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	input, ok := r.Context().Value(admittedPlanBodyKey{}).(planRecordInput)
	if !ok {
		s.writeHandlerError(w, r, errNoAdmittedCaller)
		return
	}
	s.putIssuePlanFrom(w, r, input, nil)
}

func (input planRecordInput) storeTasks() []workflowstore.PlanTask {
	if input.Tasks == nil {
		return nil
	}
	tasks := make([]workflowstore.PlanTask, len(input.Tasks))
	for i, task := range input.Tasks {
		tasks[i] = workflowstore.PlanTask(task)
	}
	return tasks
}

func (s *server) putIssuePlanFrom(w http.ResponseWriter, r *http.Request, input planRecordInput, unchanged func(workflowstore.Plan) bool) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	key := r.PathValue("key")
	tasks := input.storeTasks()
	taskForm := workflowstore.IsTaskPlan(tasks)
	ctx := r.Context()
	var project string
	var writer issueWriter
	if taskForm {
		if err := s.deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var err error
		writer, err = s.requestWriter(r, input.Actor)
		if err != nil || !writer.provesProjectDaemon(project) {
			writeError(w, r, apicode.StepWriter, "the issue's proven daemon selects its task plan")
			return
		}
	}

	if unchanged != nil {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			held, found, err := workflowstore.PlanOfIssue(r.Context(), s.deps.Store.Pool, key, id.String())
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if found && held.TaskForm() == taskForm && unchanged(held) {
				WriteJSON(w, http.StatusOK, planRecord(held))
				return
			}
		}
	}

	var archives map[string]workflowstore.TaskArchive
	graphWrite := false
	if taskForm {
		var err error
		archives, err = s.verifyTaskArchives(ctx, input.Archives)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		current, err := workflowstore.NewestPlan(ctx, s.deps.Store.Pool, key)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		graphWrite = changesTaskPlanGraph(current, tasks)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if taskForm {
		if graphWrite {
			if err := lockIssueDependencyWrite(ctx, tx, project, writer.callerProject, issueWaitsInput{}, ""); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		err = store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key),
			`select project_key from issues where key = $1`, []any{key}, &project)
		if err != nil || !writer.provesProjectDaemon(project) {
			if err == nil {
				err = errReportDaemon
			}
			s.writeHandlerError(w, r, err)
			return
		}
	} else {
		var ok bool
		project, ok = s.lockRecordedIssue(w, r, tx, key)
		if !ok {
			return
		}
	}
	previous, err := workflowstore.NewestPlan(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	document := input.document()
	if taskForm {
		if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !graphWrite && changesTaskPlanGraph(previous, tasks) {
			s.writeHandlerError(w, r, errorf(apicode.RunReportConflict, "the plan's dependencies changed while it was being selected"))
			return
		}
		if previous.TaskForm() {
			if previous.Group != input.PlanGroup {
				writeError(w, r, apicode.PlanInput, "the recorded plan experiment group is fixed")
				return
			}
			if (previous.Group == "default" || previous.Group == "owner-alone") && !slices.EqualFunc(previous.Tasks, tasks, samePlanTask) {
				writeError(w, r, apicode.PlanInput, "the plan experiment allows task text edits only")
				return
			}
		}
	}
	written, set, err := workflowstore.PutPlan(r.Context(), tx, workflowstore.PlanWrite{
		ID: r.PathValue("id"), Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: document, Tasks: tasks, Group: input.PlanGroup,
	}, actor, time.Now())
	if err == nil && len(set) != 0 {
		err = s.syncSelectedPlan(r, tx, key, project, input.Actor, written.ID, previous, taskForm, archives)
	}
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		writeError(w, r, apicode.PlanInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrPlanOtherIssue):
		writeError(w, r, apicode.PlanOtherIssue, err.Error())
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	record := planRecord(written)
	s.commitRecordWrite(w, r, tx, nil, actor, set, model.PlanRecordedEventType, func(changed []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed}
	}, record)
}

// syncSelectedPlan runs under the issue owner lock. It checks the plan that would
// actually be selected, so a positional write cannot hide task custody or receipts.
func (s *server) syncSelectedPlan(r *http.Request, tx pgx.Tx, issue, project string, actor *model.Actor, id string, previous *workflowstore.Plan, taskForm bool, archives map[string]workflowstore.TaskArchive) error {
	ctx := r.Context()
	if !taskForm && !previous.TaskForm() {
		hasSlots, err := workflowstore.HasTaskSlots(ctx, tx, issue)
		if err != nil || !hasSlots {
			return err
		}
	}
	selected, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil || selected == nil || selected.ID != id {
		return err
	}
	if !taskForm {
		writer, err := s.requestWriter(r, actor)
		if err != nil || !writer.provesProjectDaemon(project) {
			return errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
		}
		return errorf(apicode.PlanInput, "a positional plan cannot replace the selected task workflow of %s", issue)
	}
	if err := guardRemovedTasks(ctx, tx, issue, previous, selected, archives); err != nil {
		return err
	}
	return workflowstore.SyncTaskPlan(ctx, tx, issue, previous, selected)
}

func samePlanTask(a, b workflowstore.PlanTask) bool {
	// Storage omits an empty attestation list. Both forms name no targets.
	if len(a.Attests) == 0 && len(b.Attests) == 0 {
		a.Attests, b.Attests = nil, nil
	}
	return reflect.DeepEqual(a, b)
}

func changesTaskPlanGraph(previous *workflowstore.Plan, tasks []workflowstore.PlanTask) bool {
	if !previous.TaskForm() || len(previous.Tasks) != len(tasks) {
		return true
	}
	byID := make(map[string]workflowstore.PlanTask, len(previous.Tasks))
	for _, task := range previous.Tasks {
		byID[task.ID] = task
	}
	for _, task := range tasks {
		prior, found := byID[task.ID]
		if !found || prior.Merges == nil && task.Merges != nil || prior.Merges != nil && (task.Merges == nil || *prior.Merges != *task.Merges) ||
			!stringSlicePointersEqual(prior.Needs, task.Needs) || !slices.Equal(prior.Attests, task.Attests) {
			return true
		}
	}
	return false
}

func stringSlicePointersEqual(a, b *[]string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(*a, *b)
}

func (s *server) bindPlanTaskIdentities(ctx context.Context, tx pgx.Tx, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
	if document.ArtifactID == "" || document.Version == 0 {
		return nil
	}
	id, err := uuid.Parse(document.ArtifactID)
	if err != nil {
		return errorf(apicode.PlanInput, "the task plan requires a valid document id")
	}
	var ref string
	err = tx.QueryRow(ctx, `select ref_key from artifacts where id = $1 and issue_key = $2 and kind = 'doc'`, id.String(), issue).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.PlanInput, "the task plan document does not belong to %s", issue)
	}
	if err != nil {
		return err
	}
	_, stored, err := s.loadVersion(ctx, tx, id.String(), document.Version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && stored == nil {
		return errorf(apicode.PlanInput, "the task plan has no document version %d", document.Version)
	}
	if err != nil {
		return err
	}
	_, blocks, err := docs.VersionBlocks(*stored)
	if err != nil {
		return err
	}
	if err := docs.AddVersionTaskIdentities(ctx, tx, id.String(), ref, document.Version, blocks); err != nil {
		return err
	}
	byID := make(map[string]model.ArtifactBlock, len(blocks))
	for _, block := range blocks {
		if block.Type == "plan_task" && block.BlockID != "" {
			byID[block.ID] = block
		}
	}
	for i := range tasks {
		block := byID[tasks[i].ID]
		if block.BlockID == "" || tasks[i].BlockID != "" && tasks[i].BlockID != block.BlockID {
			return errorf(apicode.PlanInput, "task %s does not name its block in the selected plan document", tasks[i].ID)
		}
		tasks[i].BlockID = block.BlockID
		tasks[i].Workspace = nil
		for _, attribute := range block.Attributes {
			if attribute.Name == "workspace" {
				tasks[i].Workspace = new(attribute.Value)
				break
			}
		}
	}
	return nil
}

func (input planRecordInput) document() workflowstore.PlanDocument {
	var document workflowstore.PlanDocument
	if input.ArtifactID != nil {
		document.ArtifactID = *input.ArtifactID
	}
	if input.Version != nil {
		document.Version = *input.Version
	}
	return document
}

func (s *server) listProjectPlans(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	window, err := parsePlansWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	filter, err := parsePlansFilter(query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.deps.Store.Pool, key, window, filter)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read := model.ProjectPlans{Project: key, Issues: finished.Issues}
	if filter.Limit > 0 {
		read.Total, read.FinishedTotal = &finished.Total, &finished.FinishedTotal
	}
	WriteJSON(w, http.StatusOK, read)
}

type finishedIssuesRead struct {
	Issues               []model.FinishedIssue
	Total, FinishedTotal int
}

func projectFinishedIssues(ctx context.Context, q store.Queryer, project string, window workflowstore.Window, filter workflowstore.PlansFilter) (finishedIssuesRead, error) {
	finished, err := workflowstore.ProjectPlans(ctx, q, project, window, filter)
	if err != nil {
		return finishedIssuesRead{}, err
	}
	read := finishedIssuesRead{
		Issues:        make([]model.FinishedIssue, len(finished.Issues)),
		Total:         finished.Total,
		FinishedTotal: finished.FinishedTotal,
	}
	for index, issue := range finished.Issues {
		listed := model.FinishedIssue{
			Issue: issue.Issue, Title: issue.Title, ClosedAt: issue.ClosedAt,
			Ratings:   make([]model.PlanRating, len(issue.Ratings)),
			StartedAt: issue.StartedAt, EndedAt: issue.EndedAt, FailedSteps: issue.FailedSteps,
			SetModelSteps: model.SetModelSteps(issue.SetModelSteps),
			Fixes:         issue.Fixes,
		}
		if issue.Plan != nil {
			plan := planRecord(*issue.Plan)
			listed.Plan = &plan
		}
		if issue.Experiment != nil {
			drawn := *issue.Experiment
			listed.Experiment, listed.Variant = &drawn.Experiment, &drawn.Variant
		}
		for place, rating := range issue.Ratings {
			listed.Ratings[place] = model.PlanRating(rating)
		}
		if issue.StartedAt != nil && issue.EndedAt != nil && !issue.EndedAt.Before(*issue.StartedAt) {
			seconds := int64(issue.EndedAt.Sub(*issue.StartedAt) / time.Second)
			listed.DurationSeconds = &seconds
		}
		read.Issues[index] = listed
	}
	return read, nil
}

const projectPlansLimitMax = 100

func parsePlansWindow(query url.Values) (workflowstore.Window, error) {
	since, until, err := parseWindow(windowBound{name: "since", text: query.Get("since")}, windowBound{name: "until", text: query.Get("until")})
	return workflowstore.Window{Since: since, Until: until}, err
}

func parsePlansFilter(query url.Values) (workflowstore.PlansFilter, error) {
	plannedOrRated, present, valid := parseQueryBool(query, "planned_or_rated", false, true)
	if present && !valid {
		return workflowstore.PlansFilter{}, errorf(apicode.InvalidQuery, "planned_or_rated must be true or false")
	}
	filter := workflowstore.PlansFilter{PlannedOrRated: plannedOrRated}
	if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
		limit, err := parseEventLimit(raw, projectPlansLimitMax)
		if err != nil {
			return workflowstore.PlansFilter{}, err
		}
		filter.Limit = limit
	}
	return filter, nil
}

func planRecord(plan workflowstore.Plan) model.PlanRecord {
	record := model.PlanRecord{
		ID: plan.ID, Issue: plan.Issue, Generation: plan.Generation, Source: plan.Source, PlanGroup: plan.Group,
		Tasks: make([]model.PlanTask, len(plan.Tasks)),
	}
	if plan.Document != nil {
		document := *plan.Document
		record.ArtifactID, record.Version = &document.ArtifactID, &document.Version
	}
	for index, task := range plan.Tasks {
		record.Tasks[index] = model.PlanTask(task)
	}
	return record
}
