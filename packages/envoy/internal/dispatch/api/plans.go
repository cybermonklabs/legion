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
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type planRecordInput struct {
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
	Cancellations       []planTaskCancellation           `json:"cancellations,omitempty"`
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

type planTaskCancellation struct {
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
			body, err := readJSONBody(r, &input, route.BodyLimit.Bytes, bodyLimitRefusal(route.BodyLimit))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			logUndeclaredMembers(r, &input, body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			r = r.WithContext(context.WithValue(r.Context(), admittedPlanBodyKey{}, input))
		}
		key := r.PathValue("key")
		if textEdit, taskForm := input.planForm(input.storeTasks()); textEdit || taskForm {
			if err := s.admitTaskPlanWriter(r, key, input); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		} else {
			actor, err := s.recordedActor(r, caller, human, input.Actor)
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

// admitTaskPlanWriter admits the writer of a task plan, a task disposition or an imported plan's text
// edit. The issue's proven daemon passes; the handler then checks the plan custody it holds. Any other
// writer passes only as the issue's current plan holder: another project's daemon that relays its
// team's plan for the current plan attempt and architect, or that architect's own proven session.
func (s *server) admitTaskPlanWriter(r *http.Request, key string, input planRecordInput) error {
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		return err
	}
	project := legionProjectOf(key)
	if writer.provesProjectDaemon(project) {
		return nil
	}
	held, err := readTaskPlanHolder(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		return err
	}
	if !held.Recorded {
		return errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
	}
	return requireTaskPlanSelection(r.Context(), s.deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession)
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
		tasks[i] = task.definition()
	}
	return tasks
}

func (input planRecordInput) hasDisposition() bool {
	return len(input.Cancellations) != 0 || len(input.Transfers) != 0
}

// planForm classifies a plan write the same way for the route's caller gate and for the handler.
// A text edit names previous_version. A task plan defines a task with a task-form field, or names
// only dispositions with an empty task list. Any other write is a positional plan.
func (input planRecordInput) planForm(tasks []workflowstore.PlanTask) (textEdit, taskForm bool) {
	switch {
	case input.PreviousVersion != nil:
		return true, false
	case len(tasks) == 0:
		return false, tasks != nil && input.hasDisposition()
	}
	return false, workflowstore.IsTaskPlan(tasks)
}

func (s *server) putIssuePlanFrom(w http.ResponseWriter, r *http.Request, input planRecordInput, unchanged func(workflowstore.Plan) bool) {
	key, planID := r.PathValue("key"), r.PathValue("id")
	var actor model.Actor
	ctx := r.Context()
	var project string
	var writer issueWriter
	var holder taskPlanHolder
	var archives map[string]workflowstore.TaskArchive
	var pullReads taskPullReads
	var pullReadErr error
	document := input.document()
	tasks := input.storeTasks()
	textEdit, taskForm := input.planForm(tasks)
	hasDisposition := input.hasDisposition()
	if input.Tasks == nil {
		writeError(w, r, apicode.PlanInput, "tasks must be an array")
		return
	}
	if textEdit && (unchanged == nil || len(tasks) != 0 || len(input.Archives) != 0 ||
		hasDisposition || input.ProductionCheckRole != nil) {
		writeError(w, r, apicode.PlanInput, "an imported plan text edit can only change its document version")
		return
	}
	if !taskForm && hasDisposition {
		writeError(w, r, apicode.PlanInput, "task dispositions go only with a plan of tasks")
		return
	}
	var dispositionWrite *planDispositionWrite
	if id, err := uuid.Parse(planID); err == nil && taskForm {
		body := input
		body.Actor = nil
		encoded, err := json.Marshal(body)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		dispositionWrite = &planDispositionWrite{issue: key, id: id.String(), version: document.Version, body: encoded}
	}
	answerUnchanged := func(q queryer) bool {
		id, err := uuid.Parse(planID)
		if err != nil || taskForm && unchanged == nil {
			return false
		}
		held, found, err := workflowstore.PlanOfIssue(ctx, q, key, id.String())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return true
		}
		if !found || held.TaskForm() != taskForm {
			return false
		}
		if taskForm && !unchanged(held) || !taskForm && !input.matchesLegacyPlan(held) {
			return false
		}
		reply, err := planWriteReply(ctx, q, held, false)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return true
		}
		WriteJSON(w, http.StatusOK, reply)
		return true
	}
	graphWrite := false
	if taskForm || textEdit {
		if err := s.deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var err error
		writer, err = s.requestWriter(r, input.Actor)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if err := requireTaskPlanSelection(ctx, s.deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		holder, err = readTaskPlanHolder(ctx, s.deps.Store.Pool, key)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		actor = writer.actor
	}
	if taskForm {
		var err error
		if dispositionWrite != nil && len(input.Archives) != 0 &&
			s.answerPlanDispositionReplay(w, r, s.deps.Store.Pool, dispositionWrite, nil) {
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
		if err := s.bindPlanTaskIdentities(ctx, s.deps.Store.Pool, key, document, tasks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		pullReads, pullReadErr = s.prepareTaskPullRequests(ctx, key, writer.callerProject, tasks, func(preview []workflowstore.PlanTask) {
			keepFixedPlanRoleTypes(current, document, preview)
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, preview)
			_ = current.TransferTaskSlotKeys(preview, input.Transfers)
		})
		graphWrite = len(input.Transfers) != 0 || changesTaskPlanGraph(current, planID, tasks)
	} else if !textEdit {
		var ok bool
		actor, ok = s.requireActor(w, r, input.Actor)
		if !ok {
			return
		}
		if answerUnchanged(s.deps.Store.Pool) {
			return
		}
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var waiting removedTaskWaits
	var eligibility []model.Event
	if taskForm || textEdit {
		if graphWrite {
			if err := lockIssueDependencyWrite(ctx, tx, project, writer.callerProject, issueWaitsInput{}, ""); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			current, err := workflowstore.NewestPlan(ctx, tx, key)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			candidate := slices.Clone(tasks)
			keepFixedPlanRoleTypes(current, document, candidate)
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, candidate)
			_ = current.TransferTaskSlotKeys(candidate, input.Transfers)
			waiting, err = planRemovalWaiters(ctx, tx, current, candidate)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		} else if taskForm {
			if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if err := pullReads.lock(ctx, tx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		owners := []store.Owner{store.IssueOwner(key)}
		if holder.TeamIssue != "" && holder.TeamIssue != key {
			owners = append(owners, store.IssueOwner(holder.TeamIssue))
		}
		for issue, waiter := range waiting {
			owners = append(owners, store.IssueOwner(issue))
			if waiter.noticeIssue != issue {
				owners = append(owners, store.IssueOwner(waiter.noticeIssue))
			}
		}
		if taskForm {
			eligibility, err = events.IssueEligibilityNotices(ctx, tx, []string{key}, issueEligibilityActor)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			for _, notice := range eligibility {
				owners = append(owners, store.IssueOwner(*notice.IssueKey))
			}
		}
		err = store.LockOwnersAndRead(ctx, tx, owners,
			`select project_key from issues where key = $1`, []any{key}, &project)
		if err == nil {
			var locked taskPlanHolder
			locked, err = readTaskPlanHolder(ctx, tx, key)
			if err == nil && locked != holder {
				err = errReportStale
			}
		}
		if err == nil {
			err = requireTaskPlanSelection(ctx, tx, writer, key, project, input.PlanAttempt, input.ArchitectSession)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if textEdit {
			s.putImportedPlanText(w, r.WithContext(taskDependencyContext(ctx, writer.callerProject)), tx, key, project, planID, input, actor)
			return
		}
		if dispositionWrite != nil && s.answerPlanDispositionReplay(w, r, tx, dispositionWrite, func() { _ = tx.Rollback(ctx) }) {
			return
		}
		if !hasDisposition && answerUnchanged(tx) {
			return
		}
	} else {
		var ok bool
		project, ok = s.lockRecordedIssue(w, r, tx, key)
		if !ok {
			return
		}
		if err := s.refuseLegacyPlanWrite(r, tx, key, project, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	previous, err := workflowstore.NewestPlan(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var reasons map[string]string
	if taskForm {
		if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if previous != nil && previous.Source == workflowstore.PlanSourceOwner &&
			input.Source != nil && *input.Source == workflowstore.PlanSourceDefault &&
			input.Generation != nil && previous.Generation >= *input.Generation {
			if len(input.Transfers) != 0 {
				writeError(w, r, apicode.PlanInput, "task transfers require a newly selected plan version")
				return
			}
			tasks := make([]*workflowstore.PlanTask, len(previous.Tasks))
			for i := range previous.Tasks {
				tasks[i] = &previous.Tasks[i]
			}
			if _, err := redactVisiblePlanReferences(ctx, tx, tasks); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			reply, err := planWriteReply(ctx, tx, *previous, false)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, reply)
			return
		}
		keepFixedPlanRoleTypes(previous, document, tasks)
		previous.CarryTaskSlotKeys(planID, input.Source, input.Generation, tasks)
		if err := previous.TransferTaskSlotKeys(tasks, input.Transfers); err != nil {
			writeError(w, r, apicode.PlanInput, err.Error())
			return
		}
		if pullReadErr != nil {
			s.writeHandlerError(w, r, pullReadErr)
			return
		}
		if reasons, err = refusePlanDefectsAndCancellations(ctx, tx, key, previous, tasks, input.Cancellations); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !graphWrite && changesTaskPlanGraph(previous, planID, tasks) {
			s.writeHandlerError(w, r, errorf(apicode.RunReportConflict, "the plan's dependencies changed while it was being selected"))
			return
		}
		candidate := &workflowstore.Plan{Issue: key, Project: project, Document: &document, Tasks: tasks}
		if err := preparePlanDependencies(ctx, tx, writer.callerProject, previous, candidate); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if previous.TaskForm() {
			if previous.Group != input.PlanGroup {
				writeError(w, r, apicode.PlanInput, "the recorded plan experiment group is fixed")
				return
			}
			if previous.FixedGroup() && (hasDisposition || input.Generation == nil || *input.Generation != previous.Generation ||
				(input.ProductionCheckRole != nil && *input.ProductionCheckRole != previous.ProductionCheckRole) ||
				!previous.AllowsDefaultWorkText(heldAttestForms(previous.Tasks, tasks))) {
				writeError(w, r, apicode.PlanInput, "the recorded plan experiment allows only the default work task's text to change")
				return
			}
		} else if input.PlanGroup == "owner-alone" && (!writer.provesProjectDaemon(project) ||
			input.Source == nil || *input.Source != workflowstore.PlanSourceDefault) {
			writeError(w, r, apicode.RunReportForbidden, "only the issue's daemon may record its owner-alone experiment assignment")
			return
		}
	}
	written, set, err := workflowstore.PutPlan(r.Context(), tx, workflowstore.PlanWrite{
		ID: planID, Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: document, Tasks: tasks, Group: input.PlanGroup,
		ProductionCheckRole: input.ProductionCheckRole,
		CancelAll:           len(tasks) == 0 && len(reasons) != 0,
	}, actor, time.Now())
	var cancelledWorkers, obsoletePulls []taskNoticeMessage
	if err == nil && len(reasons) != 0 && len(set) != 0 {
		cancelledWorkers, obsoletePulls, err = readPlanCancellationNotices(ctx, tx, key, previous, reasons)
	}
	var selected *workflowstore.Plan
	if err == nil && len(set) != 0 {
		selected, eligibility, err = s.syncSelectedPlan(r, tx, planSelection{
			issue: key, project: project, actor: input.Actor, written: &written, previous: previous,
			taskForm: taskForm, graphWrite: graphWrite, reasons: reasons, archives: archives, pullReads: pullReads,
		}, eligibility)
	} else {
		eligibility = nil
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
	reply, err := planWriteReply(ctx, tx, written, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if hasDisposition {
		if dispositionWrite == nil || selected == nil || selected.ID != written.ID ||
			selected.Document != nil && selected.Document.Version != dispositionWrite.version ||
			previous != nil && previous.ID == selected.ID && reflect.DeepEqual(previous.Document, selected.Document) {
			writeError(w, r, apicode.PlanInput, "task dispositions require a newly selected plan version")
			return
		}
		s.commitPlanDisposition(w, r, tx, dispositionWrite, actor, set, record, reply, selected, waiting, cancelledWorkers, obsoletePulls, eligibility)
		return
	}
	if len(waiting) != 0 && selected != nil && selected.ID == written.ID {
		s.commitPlanWithNotices(w, r, tx, actor, set, record, reply, selected, waiting, eligibility)
		return
	}
	// A plan's plan.recorded is a record about its issue that no issue owns, so it moves no issue's sequence.
	s.commitRecordWrite(w, r, tx, nil, actor, set, model.PlanRecordedEventType, func(changed []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed}
	}, reply, eligibility...)
}

type planDispositionWrite struct {
	issue, id string
	version   int
	body      []byte
}

func (s *server) answerPlanDispositionReplay(w http.ResponseWriter, r *http.Request, q store.Queryer, sent *planDispositionWrite, release func()) bool {
	var same bool
	var record model.PlanRecord
	var eventIDs []int64
	err := q.QueryRow(r.Context(), `
		select saved.request_body = $4::jsonb, saved.answer,
		       coalesce(nullif(saved.event_ids, '{}'::bigint[]), array[saved.event_id])
		from workflow_plan_cancellation_answers saved
		join workflow_nodes plan on (plan.kind, plan.id) = (saved.plan_kind, saved.plan_id)
		where saved.plan_id = $2 and saved.plan_version = $3 and plan.attributes->>'issue' = $1`, sent.issue, sent.id, sent.version, sent.body).
		Scan(&same, &record, &eventIDs)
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
		writeError(w, r, apicode.PlanInput, "this plan version already recorded a different disposition write")
	default:
		for _, eventID := range eventIDs {
			events.ObserveCommittedID(r.Context(), eventID)
		}
		WriteJSON(w, http.StatusOK, record)
	}
	return true
}

func (s *server) commitPlanDisposition(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planDispositionWrite,
	actor model.Actor, set []string, record, reply model.PlanRecord, selected *workflowstore.Plan, waiting removedTaskWaits, cancelledWorkers, obsoletePulls []taskNoticeMessage,
	eligibility []model.Event,
) {
	ctx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	event, err := s.appendEvent(ctx, tx, model.Event{Type: model.PlanRecordedEventType, Actor: actor,
		Payload: model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	workerEvents, err := appendTaskNoticeMessages(ctx, tx, s.deps.Events, nil, event.ID, cancelledWorkers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	architectEvents, err := appendTaskNoticeMessages(ctx, tx, s.deps.Events, &sent.issue, event.ID, obsoletePulls)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, selected, waiting)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var committed []model.Event
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		committed = append([]model.Event{event}, workerEvents...)
		committed = append(committed, architectEvents...)
		committed = append(committed, appendedEvents(notices...)...)
		committed = append(committed, eligibility...)
		ids := make([]int64, 0, len(committed))
		for _, written := range committed {
			ids = append(ids, written.ID)
		}
		_, err := tx.Exec(ctx, `insert into workflow_plan_cancellation_answers
			(plan_id, plan_version, request_body, answer, event_id, event_ids)
			values ($1, $2, $3, $4, $5, $6)`, sent.id, sent.version, sent.body, reply, event.ID, ids)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, committed...)
	WriteJSON(w, http.StatusOK, reply)
}

func (input planRecordInput) matchesLegacyPlan(held workflowstore.Plan) bool {
	if input.Generation == nil || input.Source == nil {
		return false
	}
	var document workflowstore.PlanDocument
	if held.Document != nil {
		document = *held.Document
	}
	return input.document() == document && putChangesNothing(input, planHeld(input, held), noSetterRecorded, "")
}

// refuseLegacyPlanWrite runs under the issue owner lock, before a positional plan is written. Once the
// issue's plan task holds custody or the issue selects a task plan, no positional plan is written,
// selected or not.
func (s *server) refuseLegacyPlanWrite(r *http.Request, tx pgx.Tx, issue, project string, actor *model.Actor) error {
	ctx := r.Context()
	managed, err := taskPlanHasCustody(ctx, tx, issue)
	if err != nil {
		return err
	}
	if !managed {
		selected, err := workflowstore.NewestPlan(ctx, tx, issue)
		if err != nil {
			return err
		}
		managed = selected.TaskForm()
	}
	if managed {
		return s.refusePositionalPlan(r, issue, project, actor)
	}
	return nil
}

// refusePositionalPlan refuses a positional plan for an issue whose task workflow selects its plan.
// The issue's proven daemon sent plan input that cannot apply; any other writer selects no task plan.
func (s *server) refusePositionalPlan(r *http.Request, issue, project string, actor *model.Actor) error {
	writer, err := s.requestWriter(r, actor)
	if err != nil || !writer.provesProjectDaemon(project) {
		return errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
	}
	return errorf(apicode.PlanInput, "a positional plan cannot replace the selected task workflow of %s", issue)
}

// planSelection is one plan write that syncSelectedPlan checks after PutPlan stored it.
type planSelection struct {
	issue, project string
	actor          *model.Actor
	written        *workflowstore.Plan
	previous       *workflowstore.Plan
	taskForm       bool
	graphWrite     bool
	reasons        map[string]string
	archives       map[string]workflowstore.TaskArchive
	pullReads      taskPullReads
}

// syncSelectedPlan runs under the issue owner lock. It checks the plan that would
// actually be selected, so a positional write cannot hide task custody or receipts.
// For a selected task plan it then guards the removed tasks, binds the planned pull
// requests, syncs the task slots, appends the eligibility events, ends the approvals
// the change ends and owes check states for a changed graph. It answers the selected
// plan, or nil when the write selected none, and the eligibility events it appended.
func (s *server) syncSelectedPlan(r *http.Request, tx pgx.Tx, write planSelection, eligibility []model.Event) (*workflowstore.Plan, []model.Event, error) {
	ctx := r.Context()
	if !write.taskForm && !write.previous.TaskForm() {
		hasSlots, err := workflowstore.HasTaskSlots(ctx, tx, write.issue)
		if err != nil || !hasSlots {
			return nil, nil, err
		}
	}
	if write.taskForm && write.graphWrite {
		if err := assertPlanDependencyGraph(ctx, tx, write.written); err != nil {
			return nil, nil, err
		}
	}
	selected, err := workflowstore.NewestPlan(ctx, tx, write.issue)
	if err != nil || selected == nil || selected.ID != write.written.ID {
		return nil, nil, err
	}
	if !write.taskForm {
		return nil, nil, s.refusePositionalPlan(r, write.issue, write.project, write.actor)
	}
	if err := guardRemovedTasks(ctx, tx, write.issue, write.previous, selected, write.reasons, write.archives); err != nil {
		return nil, nil, err
	}
	if err := bindTaskPullRequests(ctx, tx, s.deps.Events, selected, write.pullReads); err != nil {
		return nil, nil, err
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, write.issue, write.previous, selected, write.reasons); err != nil {
		return nil, nil, err
	}
	for i := range eligibility {
		if eligibility[i], err = s.appendEvent(ctx, tx, eligibility[i]); err != nil {
			return nil, nil, err
		}
	}
	if write.previous.TaskForm() {
		if err := endChangedPlanApprovals(ctx, tx, write.issue, write.previous, selected); err != nil {
			return nil, nil, err
		}
	}
	if changesTaskPlanGraph(write.previous, selected.ID, selected.Tasks) {
		if _, err := tx.Exec(ctx, `select check_states_owe($1) where exists (
			select from workflow_task_attempt_inputs where issue_key = $1 and not attests)`, write.issue); err != nil {
			return nil, nil, err
		}
	}
	return selected, eligibility, nil
}

func (s *server) commitPlanWithNotices(w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor,
	set []string, record, reply model.PlanRecord, selected *workflowstore.Plan, waiting removedTaskWaits, eligibility []model.Event,
) {
	ctx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	planEvent, err := s.queueEvent(ledger, model.Event{Type: model.PlanRecordedEventType, Actor: actor,
		Payload: model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, selected, waiting)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, append(appendedEvents(append([]*model.Event{planEvent}, notices...)...), eligibility...)...)
	WriteJSON(w, http.StatusOK, reply)
}

func changesTaskPlanGraph(previous *workflowstore.Plan, planID string, tasks []workflowstore.PlanTask) bool {
	if !previous.TaskForm() || previous.ID != planID || len(previous.Tasks) != len(tasks) {
		return true
	}
	byID := make(map[string]workflowstore.PlanTask, len(previous.Tasks))
	for _, task := range previous.Tasks {
		byID[task.ID] = task
	}
	for _, task := range tasks {
		prior, found := byID[task.ID]
		if !found || prior.TaskKey() != task.TaskKey() || prior.ChildIssue != task.ChildIssue ||
			prior.Checking() != task.Checking() || prior.Joins() != task.Joins() || prior.ProducesWork() != task.ProducesWork() ||
			!reflect.DeepEqual(prior.Merges, task.Merges) ||
			!stringSlicePointersEqual(prior.Needs, task.Needs) || !slices.Equal(prior.Attests, task.Attests) {
			return true
		}
		if task.Needs != nil {
			for _, need := range *task.Needs {
				if workflowstore.IsQualifiedNeed(need) && !slices.ContainsFunc(prior.QualifiedNeeds, func(resolved workflowstore.TaskNeed) bool {
					return resolved.Reference == need
				}) {
					return true
				}
			}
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

func samePlanTaskStructure(left, right []workflowstore.PlanTask) bool {
	return slices.EqualFunc(left, right, func(a, b workflowstore.PlanTask) bool {
		a.Text, a.Guidance, a.RolePrompt = "", model.PlanTaskGuidance{}, nil
		b.Text, b.Guidance, b.RolePrompt = "", model.PlanTaskGuidance{}, nil
		return reflect.DeepEqual(a, b)
	})
}

// heldAttestForms answers tasks with each empty attestation list in the form its held task has.
// Storage omits an empty attestation list, so both forms name no targets.
func heldAttestForms(held, tasks []workflowstore.PlanTask) []workflowstore.PlanTask {
	if len(held) != len(tasks) {
		return tasks
	}
	compared := slices.Clone(tasks)
	for i := range compared {
		if len(compared[i].Attests) == 0 && len(held[i].Attests) == 0 {
			compared[i].Attests = held[i].Attests
		}
	}
	return compared
}

func keepFixedPlanRoleTypes(previous *workflowstore.Plan, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) {
	if document.ArtifactID == "" || !previous.FixedGroup() || len(previous.Tasks) != len(tasks) {
		return
	}
	for i, held := range previous.Tasks {
		task := &tasks[i]
		if task.ID == held.ID && task.Role == held.Role && held.Type == "" && task.Type == builtinPlanRoleType(task.Role) {
			task.Type = ""
		}
	}
}

func (s *server) bindPlanTaskIdentities(ctx context.Context, q queryer, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
	if document.ArtifactID == "" && document.Version == 0 {
		return nil
	}
	if document.ArtifactID == "" || document.Version < 1 {
		return errorf(apicode.PlanInput, "a task plan document requires an artifact id and a positive version")
	}
	ref, markdown, blocks, err := s.readPlanTaskBlocks(ctx, q, issue, document)
	if err != nil {
		return err
	}
	byID := make(map[string]model.ArtifactBlock, len(blocks))
	for _, block := range blocks {
		if block.Type == "plan_task" && block.BlockID != "" {
			byID[block.ID] = block
		}
	}
	if err := validateAuthoredPlanTasks(ref, document.Version, blocks, tasks); err != nil {
		return err
	}
	for i := range tasks {
		block := byID[tasks[i].ID]
		if block.BlockID == "" || tasks[i].BlockID != "" && tasks[i].BlockID != block.BlockID {
			return errorf(apicode.PlanInput, "task %s does not name its block in the selected plan document", tasks[i].ID)
		}
		tasks[i].BlockID = block.BlockID
		tasks[i].Workspace = nil
		tasks[i].FixesDefect = ""
		var child string
		for _, attribute := range block.Attributes {
			switch attribute.Name {
			case "workspace":
				tasks[i].Workspace = new(attribute.Value)
			case "fixes_defect":
				tasks[i].FixesDefect = attribute.Value
			case "issue":
				child = strings.TrimPrefix(attribute.Value, "dispatch://")
			}
		}
		if child != tasks[i].ChildIssue {
			return errorf(apicode.PlanInput, "task %s child_issue must match the selected plan document's issue", tasks[i].ID)
		}
	}
	return bindPlanTaskBriefs(markdown, ref, blocks, byID, tasks)
}

func validateAuthoredPlanTasks(document string, version int, blocks []model.ArtifactBlock, tasks []workflowstore.PlanTask) error {
	byID := make(map[string]model.ArtifactBlock, len(blocks))
	roles := make(map[string]model.ArtifactBlock)
	for _, block := range blocks {
		byID[block.ID] = block
		switch block.Type {
		case "plan_role":
			roles[block.ID] = block
		case "plan_task":
			if planBlockAttribute(block, "steps") != "" || planBlockAttribute(block, "owner") != "" {
				return errorf(apicode.PlanInput, "task %s in plan version %d uses a positional definition", block.ID, version)
			}
		}
	}
	details := make(map[string]string)
	runnable := make(map[string]model.ArtifactBlock)
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		parent, err := authoredTaskParent(block, document, version, byID)
		if err != nil {
			return err
		}
		if parent != "" {
			if planBlockAttribute(block, "role") != "" || planBlockAttribute(block, "merges") != "" || planBlockAttribute(block, "issue") != "" {
				return errorf(apicode.PlanInput, "detail block %s in plan version %d cannot declare a role, merge or child issue", block.ID, version)
			}
			details[block.ID] = parent
		} else {
			if planBlockAttribute(block, "role") == "" {
				return errorf(apicode.PlanInput, "runnable task %s in plan version %d needs one authored role", block.ID, version)
			}
			runnable[block.ID] = block
		}
	}
	checked := make(map[string]bool, len(details))
	for id := range details {
		path := make(map[string]bool)
		for at := id; details[at] != "" && !checked[at]; at = details[at] {
			if path[at] {
				return errorf(apicode.PlanInput, "detail block %s in plan version %d has a parent cycle", at, version)
			}
			path[at] = true
		}
		for at := range path {
			checked[at] = true
		}
	}
	sent := make(map[string]bool, len(tasks))
	for i := range tasks {
		task := &tasks[i]
		block, ok := runnable[task.ID]
		if !ok || sent[task.ID] {
			return errorf(apicode.PlanInput, "task %s does not name a distinct runnable block in plan version %d", task.ID, version)
		}
		sent[task.ID] = true
		if err := bindAuthoredPlanTask(task, block, roles[task.Role], document, version, runnable, details); err != nil {
			return err
		}
	}
	for _, block := range blocks {
		if _, ok := runnable[block.ID]; ok && !sent[block.ID] {
			return errorf(apicode.PlanInput, "the plan omits runnable task %s from version %d", block.ID, version)
		}
	}
	return nil
}

func authoredTaskParent(block model.ArtifactBlock, document string, version int, byID map[string]model.ArtifactBlock) (string, error) {
	parent := planBlockAttribute(block, "parent")
	if parent == "" {
		return "", nil
	}
	ref, ok := text.CanonicalBlockRef(parent)
	if !ok {
		return "", errorf(apicode.PlanInput, "task %s requires one Dispatch block reference as its parent", block.ID)
	}
	if ref.IssueKey+"/"+ref.ID != document {
		return "", nil
	}
	target, found := byID[ref.Block]
	if !found || !planReferenceSelectsVersion(ref, target, version) {
		return "", errorf(apicode.PlanInput, "task %s names parent %s outside the selected plan version", block.ID, parent)
	}
	if target.Type != "plan_task" {
		return "", nil
	}
	return target.ID, nil
}

func bindAuthoredPlanTask(task *workflowstore.PlanTask, block, role model.ArtifactBlock, document string, version int,
	runnable map[string]model.ArtifactBlock, details map[string]string,
) error {
	differs := func(field string) error {
		return errorf(apicode.PlanInput, "task %s must use the %s authored in plan version %d", task.ID, field, version)
	}
	if task.Role != planBlockAttribute(block, "role") || len(task.Steps) != 0 || task.Attesters != nil {
		return differs("role without positional steps or attesters")
	}
	if task.Agent != planBlockAttribute(block, "agent") {
		return differs("agent")
	}
	roleType := builtinPlanRoleType(task.Role)
	model := planBlockAttribute(block, "model")
	if roleType == "" && role.ID != "" {
		roleType = planBlockAttribute(role, "type")
		if model == "" {
			model = planBlockAttribute(role, "model")
		}
	}
	if task.Type != "" && task.Type != roleType {
		return differs("role type")
	}
	task.Type = roleType
	if task.Model != "" && task.Model != model {
		return differs("model")
	}
	if explicit := planBlockAttribute(block, "model"); explicit != "" && task.Model != explicit {
		return differs("model override")
	}
	task.Model = model
	if task.Needs == nil {
		return errorf(apicode.PlanInput, "task %s needs must be an array", task.ID)
	}
	for _, field := range []struct {
		name string
		sent []string
	}{
		{"needs", *task.Needs},
		{"attests", task.Attests},
	} {
		want, err := authoredPlanReferences(block, field.name, document, version, runnable, details)
		if err != nil {
			return err
		}
		got := slices.Clone(field.sent)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			return differs(field.name)
		}
	}
	merges := ""
	if task.Merges != nil {
		merges = strconv.FormatBool(*task.Merges)
	}
	if merges != planBlockAttribute(block, "merges") {
		return differs("merges")
	}
	if pull := planBlockAttribute(block, "pull_request"); pull != "" {
		repository, number, ok := openingPullURLParts(pull)
		if !ok || !strings.EqualFold(task.Repository, repository) || strconv.Itoa(task.PullRequest) != number {
			return differs("pull_request")
		}
	} else if task.Repository != "" || task.PullRequest != 0 {
		return differs("pull_request")
	}
	return nil
}

func authoredPlanReferences(block model.ArtifactBlock, field, document string, version int,
	runnable map[string]model.ArtifactBlock, details map[string]string,
) ([]string, error) {
	var references []string
	for _, word := range strings.Fields(planBlockAttribute(block, field)) {
		ref, isBlock := text.CanonicalBlockRef(word)
		if field == "needs" && workflowstore.IsQualifiedNeed(word) &&
			!strings.HasPrefix(word, "dispatch://"+strings.SplitN(document, "/", 2)[0]+"/") &&
			word != "dispatch://"+strings.SplitN(document, "/", 2)[0] {
			references = append(references, word)
			continue
		}
		name := word
		if isBlock && ref.IssueKey+"/"+ref.ID == document {
			name = ref.Block
			if field == "needs" && details[name] != "" && ref.Pin <= version {
				continue
			}
			target, found := runnable[name]
			if !found || !planReferenceSelectsVersion(ref, target, version) {
				return nil, errorf(apicode.PlanInput, "task %s %s names %s outside the selected plan version", block.ID, field, word)
			}
		}
		if field == "needs" && details[name] != "" {
			continue
		}
		if _, found := runnable[name]; !found {
			return nil, errorf(apicode.PlanInput, "task %s %s names %s outside the selected plan version", block.ID, field, word)
		}
		references = append(references, name)
	}
	slices.Sort(references)
	return slices.Compact(references), nil
}

func planReferenceSelectsVersion(ref text.Ref, block model.ArtifactBlock, version int) bool {
	if ref.Pin == 0 {
		return true
	}
	_, since, _ := strings.Cut(block.BlockID, "@")
	first, _ := strconv.Atoi(since)
	return first <= ref.Pin && ref.Pin <= version
}

func planBlockAttribute(block model.ArtifactBlock, name string) string {
	for _, attribute := range block.Attributes {
		if attribute.Name == name {
			return strings.TrimSpace(attribute.Value)
		}
	}
	return ""
}

func builtinPlanRoleType(role string) string {
	switch role {
	case "planner":
		return "planning"
	case "implementer":
		return "implementation"
	case "tester":
		return "testing"
	case "reviewer", "acceptance":
		return "review"
	case "joiner":
		return "joining"
	default:
		return ""
	}
}

func (s *server) readPlanTaskBlocks(ctx context.Context, q queryer, issue string, document workflowstore.PlanDocument) (string, string, []model.ArtifactBlock, error) {
	id, err := uuid.Parse(document.ArtifactID)
	if err != nil {
		return "", "", nil, errorf(apicode.PlanInput, "the task plan requires a valid document id")
	}
	var ref string
	err = q.QueryRow(ctx, `select ref_key from artifacts where id = $1 and issue_key = $2 and kind = 'doc'`, id.String(), issue).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil, errorf(apicode.PlanInput, "the task plan document does not belong to %s", issue)
	}
	if err != nil {
		return "", "", nil, err
	}
	_, stored, err := s.loadVersion(ctx, q, id.String(), document.Version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && stored == nil {
		return "", "", nil, errorf(apicode.PlanInput, "the task plan has no document version %d", document.Version)
	}
	if err != nil {
		return "", "", nil, err
	}
	markdown, blocks, err := docs.VersionBlocks(*stored)
	if err != nil {
		return "", "", nil, err
	}
	if err := docs.AddVersionTaskIdentities(ctx, q, id.String(), ref, document.Version, blocks); err != nil {
		return "", "", nil, err
	}
	return ref, markdown, blocks, nil
}

func (s *server) putImportedPlanText(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue, project, id string, input planRecordInput, actor model.Actor) {
	ctx := r.Context()
	document := input.document()
	if *input.PreviousVersion < 1 || *input.PreviousVersion >= document.Version {
		writeError(w, r, apicode.PlanInput, "an imported plan text edit requires a later version of the selected document")
		return
	}
	held, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !held.TaskForm() || held.ID != id || held.Document == nil || held.Document.ArtifactID != document.ArtifactID ||
		input.Generation == nil || *input.Generation != held.Generation || input.Source == nil || *input.Source != held.Source ||
		held.Source != workflowstore.PlanSourceOwner || input.PlanGroup != held.Group {
		s.writeHandlerError(w, r, errReportStale)
		return
	}
	var imported []byte
	err = tx.QueryRow(ctx, `select contents->'attempts' from workflow_task_imports
		where issue_key = $1 and plan_id = $2::uuid`, issue, held.ID).Scan(&imported)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.PlanInput, "only a converted plan can select a positional text edit")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if held.Document.Version == document.Version {
		if held.TextEditBaseVersion == nil || *held.TextEditBaseVersion != *input.PreviousVersion {
			s.writeHandlerError(w, r, errReportStale)
			return
		}
		reply, err := planWriteReply(ctx, tx, *held, true)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, reply)
		return
	}
	if held.Document.Version != *input.PreviousVersion {
		s.writeHandlerError(w, r, errReportStale)
		return
	}
	tasks, err := s.importedPlanText(ctx, tx, issue, held, document, imported)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var productionRole *string
	if held.ProductionCheckRole != "" {
		productionRole = &held.ProductionCheckRole
	}
	// A queued launch still needs to confirm against the original slot revision.
	written, set, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: held.ID, Issue: issue, Project: &project, Source: &held.Source, Generation: &held.Generation,
		Document: document, Tasks: tasks, Group: held.Group,
		ProductionCheckRole: productionRole,
		TextEditBaseVersion: input.PreviousVersion,
	}, actor, time.Now())
	if errors.Is(err, workflowstore.ErrTaskStale) {
		s.writeHandlerError(w, r, errReportStale)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	record := planRecord(written)
	reply, err := planWriteReply(ctx, tx, written, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.commitRecordWrite(w, r, tx, nil, actor, set, model.PlanRecordedEventType, func(fields []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: fields}
	}, reply)
}

func (s *server) refreshTaskPlanReplay(r *http.Request, stored []byte) ([]byte, error) {
	input := v2Body[planRecordInput](r)
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		return nil, err
	}
	var kept model.PlanRecord
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, err
	}
	ctx, key := r.Context(), r.PathValue("key")
	var attempts []model.PlanAttemptSummary
	err = s.inReadSnapshot(ctx, func(tx pgx.Tx) error {
		var project string
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			return err
		}
		if err := requireTaskPlanSelection(ctx, tx, writer, key, project, input.PlanAttempt, input.ArchitectSession); err != nil {
			return err
		}
		if input.hasDisposition() || kept.ArtifactID == nil || kept.Version == nil {
			return nil
		}
		held, found, err := workflowstore.PlanOfIssue(ctx, tx, key, kept.ID)
		if err != nil || !found || held.Document == nil ||
			held.Document.ArtifactID != *kept.ArtifactID || held.Document.Version != *kept.Version {
			return err
		}
		reply, err := planWriteReply(ctx, tx, held, false)
		attempts = reply.Attempts
		return err
	})
	if err != nil || input.hasDisposition() || slices.Equal(attempts, kept.Attempts) {
		return nil, err
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(stored, &answer); err != nil {
		return nil, err
	}
	delete(answer, "attempts")
	if len(attempts) != 0 {
		answer["attempts"], err = json.Marshal(attempts)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(answer)
}

func planWriteReply(ctx context.Context, q queryer, selected workflowstore.Plan, requireSelected bool) (model.PlanRecord, error) {
	record := planRecord(selected)
	if !selected.TaskForm() || selected.Document == nil {
		return record, nil
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, selected.Issue)
	if err != nil {
		return model.PlanRecord{}, err
	}
	if workflow.Plan == nil || workflow.Plan.ID != selected.ID || workflow.Plan.Document == nil || *workflow.Plan.Document != *selected.Document {
		if requireSelected {
			return model.PlanRecord{}, errReportStale
		}
		return record, nil
	}
	waits, err := workflow.TaskWaits(ctx, q)
	if err != nil {
		return model.PlanRecord{}, err
	}
	waiting := make(map[string]bool)
	for _, wait := range waits {
		if wait.Current {
			waiting[wait.Attempt] = true
		}
	}
	for _, slot := range workflow.Tasks {
		if slot.ClosedAt != nil || slot.Cancelled {
			continue
		}
		attempt := workflow.Attempt(slot.Attempt)
		if attempt == nil || !attempt.Current || attempt.TaskKey != slot.Key || attempt.Report != nil {
			continue
		}
		state := "waiting"
		if launch := attempt.LatestLaunch(); launch != nil && launch.Session != "" && !launch.Retired && launch.EndedAt == nil && !waiting[attempt.ID] {
			state = "running"
		}
		record.Attempts = append(record.Attempts, model.PlanAttemptSummary{Task: slot.ID, TaskKey: slot.Key, Attempt: attempt.ID, State: state})
	}
	return record, nil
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
	var tasks []*workflowstore.PlanTask
	for _, issue := range finished.Issues {
		if issue.Plan != nil {
			for i := range issue.Plan.Tasks {
				tasks = append(tasks, &issue.Plan.Tasks[i])
			}
		}
	}
	if _, err := redactVisiblePlanReferences(ctx, q, tasks); err != nil {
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

func redactVisiblePlanReferences(ctx context.Context, q store.Queryer, tasks []*workflowstore.PlanTask) (bool, error) {
	var issues []string
	for _, task := range tasks {
		issues = task.AppendReferenceIssues(issues)
	}
	if len(issues) == 0 {
		return false, nil
	}
	seen, err := seenIssueKeys(ctx, q, issues)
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
		unbound := slices.DeleteFunc(slices.Clone(named), func(id string) bool { return slices.Contains(recorded, strings.ToLower(id)) })
		if len(unbound) > 0 {
			checks, err := retainedCheckDefectIDs(ctx, tx, issue, unbound, true)
			if err != nil {
				return nil, err
			}
			recorded = append(recorded, checks...)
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
	if len(tasks) == 0 {
		for _, task := range previous.Tasks {
			if _, named := reasons[task.ID]; !named {
				return nil, errorf(apicode.PlanInput, "the empty plan needs a cancellation reason for task %s", task.ID)
			}
		}
	}
	return reasons, nil
}
