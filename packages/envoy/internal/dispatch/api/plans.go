package api

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type planRecordInput struct {
	Actor         *model.Actor                `json:"actor"`
	Generation    *int64                      `json:"generation" required:"true"`
	Source        *string                     `json:"source" enum:"default,owner" required:"true"`
	ArtifactID    *string                     `json:"artifact_id"`
	Version       *int                        `json:"version"`
	Tasks         []planTaskInput             `json:"tasks" required:"true"`
	Archives      []workflowstore.TaskArchive `json:"archives,omitempty"`
	PlanGroup     string                      `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	Cancellations []planTaskCancellation      `json:"cancellations,omitempty"`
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
	FixesDefect string                `json:"fixes_defect,omitempty" format:"uuid"`
}

type planTaskCancellation struct {
	Task   string `json:"task" required:"true"`
	Reason string `json:"reason" required:"true"`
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
	if !taskForm && len(input.Cancellations) > 0 {
		writeError(w, r, apicode.PlanInput, "cancellations go only with a plan of tasks")
		return
	}
	ctx := r.Context()
	var cancellationWrite *planCancellationWrite
	if id, err := uuid.Parse(r.PathValue("id")); err == nil {
		body := input
		body.Actor = nil
		encoded, err := json.Marshal(body)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		cancellationWrite = &planCancellationWrite{issue: key, id: id.String(), version: input.document().Version, body: encoded}
	}

	var project string
	var writer issueWriter
	var archives map[string]workflowstore.TaskArchive
	graphWrite := false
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
		if cancellationWrite != nil && len(input.Archives) != 0 &&
			s.answerPlanCancellationReplay(w, r, s.deps.Store.Pool, cancellationWrite, nil) {
			return
		}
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
	if cancellationWrite != nil {
		release := func() { _ = tx.Rollback(ctx) }
		if s.answerPlanCancellationReplay(w, r, tx, cancellationWrite, release) {
			return
		}
		if unchanged != nil && len(input.Cancellations) == 0 {
			held, found, err := workflowstore.PlanOfIssue(ctx, tx, key, cancellationWrite.id)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if found && held.TaskForm() == taskForm && unchanged(held) {
				release()
				WriteJSON(w, http.StatusOK, planRecord(held))
				return
			}
		}
	}
	previous, err := workflowstore.NewestPlan(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	document := input.document()
	var reasons map[string]string
	if taskForm {
		if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if reasons, err = refusePlanDefectsAndCancellations(ctx, tx, key, previous, tasks, input.Cancellations); err != nil {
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
	var selected *workflowstore.Plan
	if err == nil && len(set) != 0 {
		selected, err = s.syncSelectedPlan(r, tx, key, project, input.Actor, written.ID, previous, taskForm, archives, reasons)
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
	if len(reasons) > 0 {
		if selected == nil || selected.ID != written.ID || selected.Document != nil && selected.Document.Version != cancellationWrite.version ||
			previous != nil && previous.ID == selected.ID && reflect.DeepEqual(previous.Document, selected.Document) {
			writeError(w, r, apicode.PlanInput, "cancellations require a newly selected plan version")
			return
		}
		s.commitPlanCancellation(w, r, tx, cancellationWrite, actor, set, record)
		return
	}
	s.commitRecordWrite(w, r, tx, nil, actor, set, model.PlanRecordedEventType, func(changed []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed}
	}, record)
}

// syncSelectedPlan runs under the issue owner lock. It checks the plan that would
// actually be selected, so a positional write cannot hide task custody or receipts.
// It answers the selected plan, which a cancellation write checks is the one it wrote.
func (s *server) syncSelectedPlan(r *http.Request, tx pgx.Tx, issue, project string, actor *model.Actor, id string, previous *workflowstore.Plan, taskForm bool, archives map[string]workflowstore.TaskArchive, reasons map[string]string) (*workflowstore.Plan, error) {
	ctx := r.Context()
	if !taskForm && !previous.TaskForm() {
		hasSlots, err := workflowstore.HasTaskSlots(ctx, tx, issue)
		if err != nil || !hasSlots {
			return nil, err
		}
	}
	selected, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil || selected == nil || selected.ID != id {
		return selected, err
	}
	if !taskForm {
		writer, err := s.requestWriter(r, actor)
		if err != nil || !writer.provesProjectDaemon(project) {
			return nil, errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
		}
		return nil, errorf(apicode.PlanInput, "a positional plan cannot replace the selected task workflow of %s", issue)
	}
	if err := guardRemovedTasks(ctx, tx, issue, previous, selected, archives); err != nil {
		return nil, err
	}
	return selected, workflowstore.SyncTaskPlan(ctx, tx, issue, previous, selected, reasons)
}

func samePlanTask(a, b workflowstore.PlanTask) bool {
	// Storage omits an empty attestation list. Both forms name no targets.
	if len(a.Attests) == 0 && len(b.Attests) == 0 {
		a.Attests, b.Attests = nil, nil
	}
	return reflect.DeepEqual(a, b)
}

type planCancellationWrite struct {
	issue, id string
	version   int
	body      []byte
}

// planCancellationReplayQuery reads the answer a plan version's first cancellation write kept, the
// request body it was made with and its plan event, from the plan node's plan_cancellation_answers.
const planCancellationReplayQuery = `
	select saved->'body' = $4::jsonb, saved->'record', (saved->>'event_id')::bigint
	from workflow_nodes, lateral jsonb_extract_path(plan_cancellation_answers, $3::bigint::text) saved
	where kind = 'plan' and id = $2 and attributes->>'issue' = $1 and saved is not null`

func (s *server) answerPlanCancellationReplay(w http.ResponseWriter, r *http.Request, q store.Queryer, sent *planCancellationWrite, release func()) bool {
	var same bool
	var record model.PlanRecord
	var eventID int64
	err := q.QueryRow(r.Context(), planCancellationReplayQuery, sent.issue, sent.id, sent.version, sent.body).Scan(&same, &record, &eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if release != nil {
		release()
	}
	switch {
	case err != nil:
		s.writeHandlerError(w, r, err)
	case !same:
		writeError(w, r, apicode.PlanInput, "this plan version already recorded a different cancellation write")
	default:
		events.ObserveCommittedID(r.Context(), eventID)
		WriteJSON(w, http.StatusOK, record)
	}
	return true
}

func (s *server) commitPlanCancellation(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planCancellationWrite, actor model.Actor, set []string, record model.PlanRecord) {
	ctx := r.Context()
	event, err := s.appendEvent(ctx, tx, model.Event{Type: model.PlanRecordedEventType, Actor: actor,
		Payload: model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}})
	if err == nil {
		_, err = tx.Exec(ctx, `update workflow_nodes
			set plan_cancellation_answers = plan_cancellation_answers ||
			    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb, 'event_id', $5::bigint))
			where kind = 'plan' and id = $1`, sent.id, sent.version, sent.body, record, event.ID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	WriteJSON(w, http.StatusOK, record)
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

func refusePlanDefectsAndCancellations(
	ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan, tasks []workflowstore.PlanTask, cancellations []planTaskCancellation,
) (map[string]string, error) {
	var named []string
	for _, task := range tasks {
		if task.FixesDefect == "" {
			continue
		}
		if !isWriteID(task.FixesDefect) {
			return nil, errorf(apicode.PlanInput, "task %s names fixes_defect %q, which is no UUID of a defect report", task.ID, task.FixesDefect)
		}
		named = append(named, task.FixesDefect)
	}
	if len(named) > 0 {
		rows, err := tx.Query(ctx, `select receipt::text from workflow_task_defects where issue_key = $1 and receipt = any($2::uuid[])`, issue, named)
		if err != nil {
			return nil, err
		}
		recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			if task.FixesDefect != "" && !slices.Contains(recorded, strings.ToLower(task.FixesDefect)) {
				return nil, errorf(apicode.PlanInput, "task %s names fixes_defect %s, which is no defect report recorded on %s", task.ID, task.FixesDefect, issue)
			}
		}
	}
	if len(cancellations) == 0 {
		return nil, nil
	}
	kept := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		kept[task.TaskKey()] = true
	}
	removed := map[string]bool{}
	if previous.TaskForm() {
		for _, task := range previous.Tasks {
			if !kept[task.TaskKey()] {
				removed[task.ID] = true
			}
		}
	}
	reasons := make(map[string]string, len(cancellations))
	for _, cancellation := range cancellations {
		_, repeated := reasons[cancellation.Task]
		switch {
		case strings.TrimSpace(cancellation.Reason) == "":
			return nil, errorf(apicode.PlanInput, "the cancellation of task %s names no reason", cancellation.Task)
		case !removed[cancellation.Task]:
			return nil, errorf(apicode.PlanInput, "cancellations name task %s, which this plan version does not remove", cancellation.Task)
		case repeated:
			return nil, errorf(apicode.PlanInput, "cancellations name task %s twice", cancellation.Task)
		}
		reasons[cancellation.Task] = cancellation.Reason
	}
	return reasons, nil
}
