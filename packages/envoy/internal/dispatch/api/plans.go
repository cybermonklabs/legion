package api

import (
	"context"
	"encoding/json"
	"errors"

	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) authorizeStoredPlanEdit(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	input := core.V2Body[core.PlanRecordInput](r)
	if input.PreviousVersion == nil {
		return true
	}
	writer, _, err := s.ResolveRequestWriter(r, input.Actor)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return false
	}
	key := r.PathValue("key")
	if err := core.RequireTaskPlanSelection(r.Context(), s.Deps.Store.Pool, writer, key, core.LegionProjectOf(key), input.PlanAttempt, input.ArchitectSession); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func lockedEligibilityNotices(ctx context.Context, tx pgx.Tx, blockers, locked []string) ([]model.Event, error) {
	notices, err := events.IssueEligibilityNotices(ctx, tx, blockers, core.IssueEligibilityActor)
	return slices.DeleteFunc(notices, func(notice model.Event) bool {
		return !slices.Contains(locked, *notice.IssueKey)
	}), err
}

func (s *server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	input, ok := r.Context().Value(core.AdmittedPlanBodyKey{}).(core.PlanRecordInput)
	if !ok {
		s.WriteHandlerError(w, r, core.ErrNoAdmittedCaller)
		return
	}
	s.putIssuePlanFrom(w, r, input, nil)
}

func (s *server) putIssuePlanFrom(w http.ResponseWriter, r *http.Request, input core.PlanRecordInput, unchanged func(workflowstore.Plan) bool) {
	key, planID := r.PathValue("key"), r.PathValue("id")
	var actor model.Actor
	ctx := r.Context()
	core.MarkDependencyWrite(ctx)
	var project string
	var writer core.IssueWriter
	var holder core.TaskPlanHolder
	var archives map[string]verifiedTaskArchive
	var pullReads taskPullReads
	var pullReadErr error
	document := input.Document()
	tasks := input.StoreTasks()
	textEdit, taskForm := input.PlanForm(tasks)
	hasDisposition := input.HasDisposition()
	if textEdit && (unchanged == nil || input.Tasks == nil || len(tasks) != 0 || len(input.Archives) != 0 ||
		hasDisposition || input.ProductionCheckRole != nil) {
		core.WriteError(w, r, apicode.PlanInput, "an imported plan text edit can only change its document version")
		return
	}
	if !taskForm && hasDisposition {
		core.WriteError(w, r, apicode.PlanInput, "task dispositions go only with a plan of tasks")
		return
	}
	var dispositionWrite *planDispositionWrite
	if id, err := uuid.Parse(planID); err == nil && taskForm {
		body := input
		body.Actor = nil
		encoded, err := json.Marshal(body)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		dispositionWrite = &planDispositionWrite{issue: key, id: id.String(), version: document.Version, body: encoded}
	}
	answerUnchanged := func(q core.Queryer) bool {
		id, err := uuid.Parse(planID)
		if err != nil || taskForm && unchanged == nil {
			return false
		}
		held, found, err := workflowstore.PlanOfIssue(ctx, q, key, id.String())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return true
		}
		if !found || held.TaskForm() != taskForm {
			return false
		}
		if taskForm && !unchanged(held) || !taskForm && !input.MatchesLegacyPlan(held) {
			return false
		}
		core.WriteJSON(w, http.StatusOK, core.PlanRecord(held))
		return true
	}
	graphWrite := false
	if taskForm || textEdit {
		if err := s.Deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		var err error
		writer, err = s.RequestWriter(r, input.Actor)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if err := core.RequireTaskPlanSelection(ctx, s.Deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		holder, err = core.ReadTaskPlanHolder(ctx, s.Deps.Store.Pool, key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		actor = writer.Actor
	}
	if taskForm {
		var err error
		if dispositionWrite != nil && len(input.Archives) != 0 &&
			s.answerPlanDispositionReplay(w, r, s.Deps.Store.Pool, dispositionWrite, nil) {
			return
		}
		current, err := workflowstore.NewestPlan(ctx, s.Deps.Store.Pool, key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		archives, err = s.verifyTaskArchives(ctx, key, current, input.Archives)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := s.bindPlanTaskIdentities(ctx, s.Deps.Store.Pool, key, document, tasks); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		pullReads, pullReadErr = s.prepareTaskPullRequests(ctx, key, writer.CallerProject, current, tasks, func(preview []workflowstore.PlanTask) {
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, preview)
			_ = current.TransferTaskSlotKeys(preview, input.Transfers)
		})
		graphWrite = len(input.Transfers) != 0 || changesTaskPlanGraph(current, planID, tasks)
	} else if !textEdit {
		var ok bool
		actor, ok = s.RequireActor(w, r, input.Actor)
		if !ok {
			return
		}
		if answerUnchanged(s.Deps.Store.Pool) {
			return
		}
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var dependencies planDependencies
	var eligibility []model.Event
	if taskForm || textEdit {
		if graphWrite {
			dependencies, err = s.lockPlanDependencies(ctx, tx, planLock{
				caller: writer.CallerProject,
				plan:   workflowstore.Plan{Issue: key, Project: project, Document: &document, Tasks: tasks},
				carry: func(held *workflowstore.Plan, tasks []workflowstore.PlanTask) {
					held.CarryTaskSlotKeys(planID, input.Source, input.Generation, tasks)
					_ = held.TransferTaskSlotKeys(tasks, input.Transfers)
				},
			})
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if err := pullReads.lock(ctx, tx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		owners := []store.Owner{store.IssueOwner(key)}
		if holder.TeamIssue != "" && holder.TeamIssue != key {
			owners = append(owners, store.IssueOwner(holder.TeamIssue))
		}
		for issue, waiter := range dependencies.waiting {
			owners = append(owners, store.IssueOwner(issue))
			if waiter.noticeIssue != issue {
				owners = append(owners, store.IssueOwner(waiter.noticeIssue))
			}
		}
		var waitingOn []string
		if taskForm {
			waitingOn, err = core.IssuesWaitingOn(ctx, tx, []string{key})
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			for _, issue := range waitingOn {
				owners = append(owners, store.IssueOwner(issue))
			}
		}
		err = store.LockOwnersAndRead(ctx, tx, owners,
			`select project_key from issues where key = $1`, []any{key}, &project)
		if err == nil {
			var locked core.TaskPlanHolder
			locked, err = core.ReadTaskPlanHolder(ctx, tx, key)
			if err == nil && locked != holder {
				err = core.ErrReportStale
			}
		}
		if err == nil {
			err = core.RequireTaskPlanSelection(ctx, tx, writer, key, project, input.PlanAttempt, input.ArchitectSession)
		}
		if err == nil && taskForm {
			eligibility, err = lockedEligibilityNotices(ctx, tx, []string{key}, waitingOn)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if textEdit {
			s.putImportedPlanText(w, r.WithContext(core.TaskDependencyContext(ctx, writer.CallerProject)), tx, key, project, planID, input, actor)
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
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	previous, err := workflowstore.NewestPlan(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var reasons map[string]string
	if taskForm {
		ownerPlan := previous != nil && previous.Source == workflowstore.PlanSourceOwner ||
			input.Source != nil && *input.Source == workflowstore.PlanSourceOwner
		if len(tasks) == 0 && len(input.Cancellations) != 0 && ownerPlan {
			if !previous.TaskForm() || len(previous.Tasks) == 0 || previous.Source != workflowstore.PlanSourceOwner ||
				input.Source == nil || *input.Source != workflowstore.PlanSourceOwner || previous.ID != planID ||
				previous.Document == nil || input.Generation == nil || previous.Generation != *input.Generation {
				s.WriteHandlerError(w, r, core.ErrReportStale)
				return
			}
			if previous.Document.ArtifactID != document.ArtifactID {
				s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportConflict,
					"cancellation names document %s, and the selected plan uses %s", document.ArtifactID, previous.Document.ArtifactID))
				return
			}
			if document.Version <= previous.Document.Version {
				s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportConflict,
					"cancellation document %s version %d must be newer than the selected version %d",
					document.ArtifactID, document.Version, previous.Document.Version))
				return
			}
			if err := s.requireAuthoredCancellation(ctx, tx, key, previous, document); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		} else if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if previous != nil && previous.Source == workflowstore.PlanSourceOwner &&
			input.Source != nil && *input.Source == workflowstore.PlanSourceDefault &&
			input.Generation != nil && previous.Generation >= *input.Generation {
			if len(input.Transfers) != 0 {
				core.WriteError(w, r, apicode.PlanInput, "task transfers require a newly selected plan version")
				return
			}
			tasks := make([]*workflowstore.PlanTask, len(previous.Tasks))
			for i := range previous.Tasks {
				tasks[i] = &previous.Tasks[i]
			}
			if _, err := core.RedactVisiblePlanReferences(ctx, tx, tasks); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			core.WriteJSON(w, http.StatusOK, core.PlanRecord(*previous))
			return
		}
		previous.CarryTaskSlotKeys(planID, input.Source, input.Generation, tasks)
		if err := previous.TransferTaskSlotKeys(tasks, input.Transfers); err != nil {
			core.WriteError(w, r, apicode.PlanInput, err.Error())
			return
		}
		if pullReadErr != nil {
			s.WriteHandlerError(w, r, pullReadErr)
			return
		}
		if reasons, err = refusePlanDefectsAndCancellations(ctx, tx, key, previous, tasks, input.Cancellations); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !graphWrite && changesTaskPlanGraph(previous, planID, tasks) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportConflict, "the plan's dependencies changed while it was being selected"))
			return
		}
		if dependencies.refusal != nil {
			s.WriteHandlerError(w, r, dependencies.refusal)
			return
		}
		candidate := &workflowstore.Plan{Issue: key, Project: project, Document: &document, Tasks: tasks}
		if err := preparePlanDependencies(ctx, tx, writer.CallerProject, previous, candidate); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if previous.TaskForm() {
			if previous.Group != input.PlanGroup {
				core.WriteError(w, r, apicode.PlanInput, "the recorded plan experiment group is fixed")
				return
			}
			if previous.FixedGroup() && (hasDisposition || input.Generation == nil || *input.Generation != previous.Generation ||
				(input.ProductionCheckRole != nil && *input.ProductionCheckRole != previous.ProductionCheckRole) ||
				!previous.AllowsDefaultWorkText(heldAttestForms(previous.Tasks, tasks))) {
				core.WriteError(w, r, apicode.PlanInput, "the recorded plan experiment allows only the default work task's text to change")
				return
			}
		} else if input.PlanGroup == "owner-alone" && (!writer.ProvesProjectDaemon(project) ||
			input.Source == nil || *input.Source != workflowstore.PlanSourceDefault) {
			core.WriteError(w, r, apicode.RunReportForbidden, "only the issue's daemon may record its owner-alone experiment assignment")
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
			taskForm: taskForm, trees: dependencies.trees, reasons: reasons, archives: archives, pullReads: pullReads,
		}, eligibility)
	} else {
		eligibility = nil
	}
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		core.WriteError(w, r, apicode.PlanInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrPlanOtherIssue):
		core.WriteError(w, r, apicode.PlanOtherIssue, err.Error())
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	record := core.PlanRecord(written)
	if hasDisposition {
		if dispositionWrite == nil || selected == nil || selected.ID != written.ID ||
			selected.Document != nil && selected.Document.Version != dispositionWrite.version ||
			previous != nil && previous.ID == selected.ID && reflect.DeepEqual(previous.Document, selected.Document) {
			core.WriteError(w, r, apicode.PlanInput, "task dispositions require a newly selected plan version")
			return
		}
		s.commitPlanDisposition(w, r, tx, dispositionWrite, actor, set, record, selected, dependencies.waiting, cancelledWorkers, obsoletePulls, eligibility)
		return
	}
	if len(dependencies.waiting) != 0 && selected != nil && selected.ID == written.ID {
		s.commitPlanWithNotices(w, r, tx, actor, written, set, selected, dependencies.waiting, eligibility)
		return
	}
	// A plan's plan.recorded is a record about its issue that no issue owns, so it moves no issue's sequence.
	s.commitRecordWrite(w, r, tx, set, func(changed []string) model.Event {
		return model.PlanRecorded.New(model.Event{}, actor, model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed})
	}, record, eligibility...)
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
		s.WriteHandlerError(w, r, err)
	case !same:
		core.WriteError(w, r, apicode.PlanInput, "this plan version already recorded a different disposition write")
	default:
		for _, eventID := range eventIDs {
			events.ObserveCommittedID(r.Context(), eventID)
		}
		core.WriteJSON(w, http.StatusOK, record)
	}
	return true
}

func (s *server) commitPlanDisposition(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planDispositionWrite,
	actor model.Actor, set []string, record model.PlanRecord, selected *workflowstore.Plan, waiting removedTaskWaits, cancelledWorkers, obsoletePulls []taskNoticeMessage,
	eligibility []model.Event,
) {
	ctx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	event, err := s.AppendEvent(ctx, tx, model.PlanRecorded.New(model.Event{}, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workerEvents, err := appendTaskNoticeMessages(ctx, tx, s.Deps.Events, nil, event.ID, cancelledWorkers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	architectEvents, err := appendTaskNoticeMessages(ctx, tx, s.Deps.Events, &sent.issue, event.ID, obsoletePulls)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, selected, waiting)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var committed []model.Event
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		committed = append([]model.Event{event}, workerEvents...)
		committed = append(committed, architectEvents...)
		committed = append(committed, core.AppendedEvents(notices...)...)
		committed = append(committed, eligibility...)
		ids := make([]int64, 0, len(committed))
		for _, written := range committed {
			ids = append(ids, written.ID)
		}
		_, err := tx.Exec(ctx, `insert into workflow_plan_cancellation_answers
			(plan_id, plan_version, request_body, answer, event_id, event_ids)
			values ($1, $2, $3, $4, $5, $6)`, sent.id, sent.version, sent.body, record, event.ID, ids)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, committed...)
	core.WriteJSON(w, http.StatusOK, record)
}

// refuseLegacyPlanWrite runs under the issue owner lock, before a positional plan is written. Once the
// issue's plan task holds custody or the issue selects a task plan, no positional plan is written,
// selected or not.
func (s *server) refuseLegacyPlanWrite(r *http.Request, tx pgx.Tx, issue, project string, actor *model.Actor) error {
	managed, err := core.RunsTaskWorkflow(r.Context(), tx, issue)
	if err != nil || !managed {
		return err
	}
	return s.refusePositionalPlan(r, issue, project, actor)
}

// refusePositionalPlan refuses a positional plan for an issue whose task workflow selects its plan.
// The issue's proven daemon sent plan input that cannot apply; any other writer selects no task plan.
func (s *server) refusePositionalPlan(r *http.Request, issue, project string, actor *model.Actor) error {
	writer, err := s.RequestWriter(r, actor)
	if err != nil || !writer.ProvesProjectDaemon(project) {
		return core.Errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
	}
	return core.Errorf(apicode.PlanInput, "a positional plan cannot replace the selected task workflow of %s", issue)
}

// planSelection is one plan write that syncSelectedPlan checks after PutPlan stored it.
type planSelection struct {
	issue, project string
	actor          *model.Actor
	written        *workflowstore.Plan
	previous       *workflowstore.Plan
	taskForm       bool
	trees          *treelocks.Trees
	reasons        map[string]string
	archives       map[string]verifiedTaskArchive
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
	if write.taskForm && write.trees != nil {
		if err := assertPlanDependencyGraph(ctx, tx, write.trees, write.written); err != nil {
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
	if err := guardRemovedTasks(ctx, tx, write.issue, write.previous, selected, write.reasons, write.archives, write.pullReads.removed); err != nil {
		return nil, nil, err
	}
	if err := bindTaskPullRequests(ctx, tx, s.Deps.Events, selected, write.pullReads); err != nil {
		return nil, nil, err
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, write.issue, write.previous, selected, write.reasons); err != nil {
		return nil, nil, err
	}
	for i := range eligibility {
		if eligibility[i], err = s.AppendEvent(ctx, tx, eligibility[i]); err != nil {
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
	written workflowstore.Plan, set []string, selected *workflowstore.Plan, waiting removedTaskWaits, eligibility []model.Event,
) {
	ctx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	record := core.PlanRecord(written)
	planEvent, err := s.QueueEvent(ledger, model.PlanRecorded.New(model.Event{}, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, selected, waiting)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, append(core.AppendedEvents(append([]*model.Event{planEvent}, notices...)...), eligibility...)...)
	core.WriteJSON(w, http.StatusOK, record)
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
				if _, held := heldNeed(&prior, need); !held && workflowstore.IsQualifiedNeed(need) {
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

func (s *server) requireAuthoredCancellation(ctx context.Context, q core.Queryer, issue string, selected *workflowstore.Plan, replacement workflowstore.PlanDocument) error {
	_, _, blocks, err := s.readPlanTaskBlocks(ctx, q, issue, *selected.Document)
	if err != nil {
		return err
	}
	authored := make(map[string]bool, len(selected.Tasks))
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		for _, attribute := range block.Attributes {
			if attribute.Name == "role" && attribute.Value != "" {
				authored[block.ID] = true
			}
		}
	}
	for _, task := range selected.Tasks {
		if !authored[task.ID] {
			return core.Errorf(apicode.PlanInput, "task %s in the selected plan document must use task-form before cancellation", task.ID)
		}
	}
	_, _, blocks, err = s.readPlanTaskBlocks(ctx, q, issue, replacement)
	if err != nil {
		return err
	}
	for _, block := range blocks {
		if block.Type == "plan_task" {
			return core.Errorf(apicode.PlanInput, "task %s must be removed from the new plan document before selecting an empty plan", block.ID)
		}
	}
	return nil
}

func (s *server) bindPlanTaskIdentities(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
	if document.ArtifactID == "" || document.Version == 0 {
		return nil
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
	for i := range tasks {
		block := byID[tasks[i].ID]
		if block.BlockID == "" || tasks[i].BlockID != "" && tasks[i].BlockID != block.BlockID {
			return core.Errorf(apicode.PlanInput, "task %s does not name its block in the selected plan document", tasks[i].ID)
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
			return core.Errorf(apicode.PlanInput, "task %s child_issue must match the selected plan document's issue", tasks[i].ID)
		}
	}
	return bindPlanTaskBriefs(markdown, ref, blocks, byID, tasks)
}

func (s *server) readPlanTaskBlocks(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument) (string, string, []model.ArtifactBlock, error) {
	id, err := uuid.Parse(document.ArtifactID)
	if err != nil {
		return "", "", nil, core.Errorf(apicode.PlanInput, "the task plan requires a valid document id")
	}
	var ref string
	err = q.QueryRow(ctx, `select ref_key from artifacts where id = $1 and issue_key = $2 and kind = 'doc'`, id.String(), issue).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil, core.Errorf(apicode.PlanInput, "the task plan document does not belong to %s", issue)
	}
	if err != nil {
		return "", "", nil, err
	}
	_, stored, err := s.LoadVersion(ctx, q, id.String(), document.Version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && stored == nil {
		return "", "", nil, core.Errorf(apicode.PlanInput, "the task plan has no document version %d", document.Version)
	}
	if err != nil {
		return "", "", nil, err
	}
	markdown, blocks, err := docs.VersionBlocks(id.String(), *stored)
	if err != nil {
		return "", "", nil, err
	}
	if err := docs.AddVersionTaskIdentities(ctx, q, id.String(), ref, document.Version, blocks); err != nil {
		return "", "", nil, err
	}
	return ref, markdown, blocks, nil
}

func (s *server) putImportedPlanText(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue, project, id string, input core.PlanRecordInput, actor model.Actor) {
	ctx := r.Context()
	document := input.Document()
	if *input.PreviousVersion < 1 || *input.PreviousVersion >= document.Version {
		core.WriteError(w, r, apicode.PlanInput, "an imported plan text edit requires a later version of the selected document")
		return
	}
	held, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !held.TaskForm() || held.ID != id || held.Document == nil || held.Document.ArtifactID != document.ArtifactID ||
		input.Generation == nil || *input.Generation != held.Generation || input.Source == nil || *input.Source != held.Source ||
		held.Source != workflowstore.PlanSourceOwner || input.PlanGroup != held.Group {
		s.WriteHandlerError(w, r, core.ErrReportStale)
		return
	}
	var imported []byte
	err = tx.QueryRow(ctx, `select contents->'attempts' from workflow_task_imports
		where issue_key = $1 and plan_id = $2::uuid`, issue, held.ID).Scan(&imported)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.PlanInput, "only a converted plan can select a positional text edit")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if held.Document.Version == document.Version {
		if held.TextEditBaseVersion == nil || *held.TextEditBaseVersion != *input.PreviousVersion {
			s.WriteHandlerError(w, r, core.ErrReportStale)
			return
		}
		reply, err := importedPlanTextReply(ctx, tx, *held)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, reply)
		return
	}
	if held.Document.Version != *input.PreviousVersion {
		s.WriteHandlerError(w, r, core.ErrReportStale)
		return
	}
	tasks, err := s.importedPlanText(ctx, tx, issue, held, document, imported)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
		s.WriteHandlerError(w, r, core.ErrReportStale)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	record := core.PlanRecord(written)
	reply, err := importedPlanTextReply(ctx, tx, written)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.commitRecordWrite(w, r, tx, set, func(fields []string) model.Event {
		return model.PlanRecorded.New(model.Event{}, actor, model.PlanRecordedEventPayload{PlanRecord: record, Changed: fields})
	}, reply)
}

func importedPlanTextReply(ctx context.Context, tx pgx.Tx, selected workflowstore.Plan) (model.PlanRecord, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, selected.Issue)
	if err != nil {
		return model.PlanRecord{}, err
	}
	if workflow.Plan == nil || workflow.Plan.ID != selected.ID || workflow.Plan.Document == nil || *workflow.Plan.Document != *selected.Document {
		return model.PlanRecord{}, core.ErrReportStale
	}
	waits, err := workflow.TaskWaits(ctx, tx)
	if err != nil {
		return model.PlanRecord{}, err
	}
	waiting := make(map[string]bool)
	for _, wait := range waits {
		if wait.Current {
			waiting[wait.Attempt] = true
		}
	}
	record := core.PlanRecord(selected)
	for _, slot := range workflow.Tasks {
		if slot.ClosedAt != nil || slot.Cancelled {
			continue
		}
		attempt := workflow.Attempt(slot.Attempt)
		if attempt == nil || !attempt.Current || attempt.PlanID != selected.ID || attempt.TaskKey != slot.Key || attempt.Report != nil {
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

func (s *server) listProjectPlans(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	window, err := parsePlansWindow(query)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	filter, err := parsePlansFilter(query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.Deps.Store.Pool, key, window, filter)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := model.ProjectPlans{Project: key, Issues: finished.Issues}
	if filter.Limit > 0 {
		read.Total, read.FinishedTotal = &finished.Total, &finished.FinishedTotal
	}
	core.WriteJSON(w, http.StatusOK, read)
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
	if _, err := core.RedactVisiblePlanReferences(ctx, q, tasks); err != nil {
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
			plan := core.PlanRecord(*issue.Plan)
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
	since, until, err := core.ParseWindow(core.WindowBound{Name: "since", Text: query.Get("since")}, core.WindowBound{Name: "until", Text: query.Get("until")})
	return workflowstore.Window{Since: since, Until: until}, err
}

func parsePlansFilter(query url.Values) (workflowstore.PlansFilter, error) {
	plannedOrRated, present, valid := apiform.QueryBool(query, "planned_or_rated", false, true)
	if present && !valid {
		return workflowstore.PlansFilter{}, core.Errorf(apicode.InvalidQuery, "planned_or_rated must be true or false")
	}
	filter := workflowstore.PlansFilter{PlannedOrRated: plannedOrRated}
	if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
		limit, err := core.ParseEventLimit(raw, projectPlansLimitMax)
		if err != nil {
			return workflowstore.PlansFilter{}, err
		}
		filter.Limit = limit
	}
	return filter, nil
}

func refusePlanDefectsAndCancellations(
	ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan, tasks []workflowstore.PlanTask, cancellations []core.PlanTaskCancellation,
) (map[string]string, error) {
	var named []string
	for _, task := range tasks {
		if task.FixesDefect == "" {
			continue
		}
		if !core.IsWriteID(task.FixesDefect) {
			return nil, core.Errorf(apicode.PlanInput, "task %s names fixes_defect %q, which is no UUID of a defect report", task.ID, task.FixesDefect)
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
			checks, err := core.RetainedCheckDefectIDs(ctx, tx, issue, unbound, true)
			if err != nil {
				return nil, err
			}
			recorded = append(recorded, checks...)
		}
		for _, task := range tasks {
			if task.FixesDefect != "" && !slices.Contains(recorded, strings.ToLower(task.FixesDefect)) {
				return nil, core.Errorf(apicode.PlanInput, "task %s names fixes_defect %s, which is no defect report recorded on %s", task.ID, task.FixesDefect, issue)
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
			return nil, core.Errorf(apicode.PlanInput, "the cancellation of task %s names no reason", cancellation.Task)
		case !removed[cancellation.Task]:
			return nil, core.Errorf(apicode.PlanInput, "cancellations name task %s, which this plan version does not remove", cancellation.Task)
		case repeated:
			return nil, core.Errorf(apicode.PlanInput, "cancellations name task %s twice", cancellation.Task)
		}
		reasons[cancellation.Task] = cancellation.Reason
	}
	if len(tasks) == 0 {
		for _, task := range previous.Tasks {
			if _, named := reasons[task.ID]; !named {
				return nil, core.Errorf(apicode.PlanInput, "the empty plan needs a cancellation reason for task %s", task.ID)
			}
		}
	}
	return reasons, nil
}
