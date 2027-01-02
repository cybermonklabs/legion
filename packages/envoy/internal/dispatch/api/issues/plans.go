package issues

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) authorizeStoredPlanEdit(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	input := core.V2Body[core.PlanRecordInput](r)
	if input.PreviousVersion == nil {
		return stored, true
	}
	writer, _, err := s.ResolveRequestWriter(r, input.Actor)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return nil, false
	}
	key, tasks := r.PathValue("key"), input.StoreTasks()
	_, taskForm := input.PlanForm(tasks)
	if err := core.RequireTaskPlanVersion(r.Context(), s.Deps.Store.Pool, writer, key, core.LegionProjectOf(key), input.PlanAttempt, input.ArchitectSession, planVersionTasks(taskForm, tasks)); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return stored, true
}

func lockedEligibilityNotices(ctx context.Context, tx pgx.Tx, blockers, locked []string, writer model.Actor) ([]model.Event, error) {
	notices, err := events.IssueEligibilityNotices(ctx, tx, blockers, issuekit.IssueEligibilityActor.After(writer))
	return slices.DeleteFunc(notices, func(notice model.Event) bool {
		return !slices.Contains(locked, *notice.IssueKey)
	}), err
}

// planVersionTasks answers the tasks of a plan write of tasks, and nil for any other write.
func planVersionTasks(taskForm bool, tasks []workflowstore.PlanTask) []workflowstore.PlanTask {
	if !taskForm {
		return nil
	}
	return tasks
}

func (s *Server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	input, ok := r.Context().Value(core.AdmittedPlanBodyKey{}).(core.PlanRecordInput)
	if !ok {
		s.WriteHandlerError(w, r, core.ErrNoAdmittedCaller)
		return
	}
	s.putIssuePlanFrom(w, r, input, nil)
}

func (s *Server) putIssuePlanFrom(w http.ResponseWriter, r *http.Request, input core.PlanRecordInput, unchanged func(workflowstore.Plan) bool) {
	gitHub := planGitHubReads{
		archives: sync.OnceValues(func() (map[string]workflowstore.TaskArchive, error) {
			return s.verifyTaskArchives(r.Context(), input.Archives)
		}),
		pulls: originalTaskPulls{},
	}
	s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.putIssuePlanUnderSchema(w, r, input, unchanged, gitHub)
	})
}

type planGitHubReads struct {
	archives func() (map[string]workflowstore.TaskArchive, error)
	pulls    originalTaskPulls
}

func (s *Server) putIssuePlanUnderSchema(w http.ResponseWriter, r *http.Request, input core.PlanRecordInput, unchanged func(workflowstore.Plan) bool, gitHub planGitHubReads) {
	key, planID := r.PathValue("key"), r.PathValue("id")
	var actor model.Actor
	ctx := r.Context()
	var project string
	var writer core.IssueWriter
	var holder core.TaskPlanHolder
	var archives map[string]workflowstore.TaskArchive
	var pullReads taskPullReads
	var pullReadErr error
	document := input.Document()
	tasks := input.StoreTasks()
	textEdit, taskForm := input.PlanForm(tasks)
	hasDisposition := input.HasDisposition()
	if textEdit && (unchanged == nil || input.Tasks == nil || len(tasks) != 0 || len(input.Archives) != 0 || hasDisposition) {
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
		routing.WriteJSON(w, http.StatusOK, core.PlanRecord(held))
		return true
	}
	graphWrite := false
	if taskForm || textEdit {
		var err error
		if project, err = issues.ProjectOf(ctx, s.Deps.Store.Pool, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		writer, err = s.RequestWriter(r, input.Actor)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if err := core.RequireTaskPlanVersion(ctx, s.Deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession, planVersionTasks(taskForm, tasks)); err != nil {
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
	var defectChecks []displaymodel.CheckBlock
	if taskForm {
		var err error
		if dispositionWrite != nil && len(input.Archives) != 0 &&
			s.answerPlanDispositionReplay(w, r, s.Deps.Store.Pool, dispositionWrite, nil) {
			return
		}
		archives, err = gitHub.archives()
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		current, err := workflowstore.NewestPlan(ctx, s.Deps.Store.Pool, key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := s.bindPlanTaskIdentities(ctx, s.Deps.Store.Pool, key, document, tasks); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if defectChecks, err = s.readCheckDefectChecks(ctx, key, tasks); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		pullReads, pullReadErr = s.prepareTaskPullRequests(ctx, key, writer.CallerProject, tasks, gitHub.pulls, func(preview []workflowstore.PlanTask) {
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, preview)
			_ = current.TransferTaskSlotKeys(preview, input.Transfers)
		})
		graphWrite = len(input.Transfers) != 0 || changesTaskPlanGraph(current, planID, tasks) ||
			current != nil && current.MergeMode != input.MergeMode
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
	var dependencies issuekit.PlanDependencies
	var eligibility []model.Event
	if taskForm || textEdit {
		if graphWrite {
			dependencies, err = issuekit.Of(s.Server).LockPlanDependencies(ctx, tx, issuekit.PlanLock{
				Caller: writer.CallerProject,
				Plan:   workflowstore.Plan{Issue: key, Project: project, Document: &document, Tasks: tasks, MergeMode: input.MergeMode},
				Carry: func(held *workflowstore.Plan, tasks []workflowstore.PlanTask) {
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
		for issue, waiter := range dependencies.Waiting {
			owners = append(owners, store.IssueOwner(issue))
			if waiter.NoticeIssue != issue {
				owners = append(owners, store.IssueOwner(waiter.NoticeIssue))
			}
		}
		var waitingOn []string
		if taskForm {
			waitingOn, err = pullReads.issuesToTell(ctx, tx, key)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			for _, issue := range waitingOn {
				owners = append(owners, store.IssueOwner(issue))
			}
			pullReads.locked = append([]string{key}, waitingOn...)
		}
		project, err = issues.LockedProjectOf(ctx, tx, key, owners...)
		if err == nil {
			var locked core.TaskPlanHolder
			locked, err = core.ReadTaskPlanHolder(ctx, tx, key)
			if err == nil && locked != holder {
				err = core.ErrReportStale
			}
		}
		if err == nil {
			err = core.RequireTaskPlanVersion(ctx, tx, writer, key, project, input.PlanAttempt, input.ArchitectSession, planVersionTasks(taskForm, tasks))
		}
		if err == nil && taskForm {
			eligibility, err = lockedEligibilityNotices(ctx, tx, []string{key}, waitingOn, actor)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if textEdit {
			s.putImportedPlanText(w, r.WithContext(legionkit.TaskDependencyContext(ctx, writer.CallerProject)), tx, key, project, planID, input, actor)
			return
		}
		if dispositionWrite != nil && s.answerPlanDispositionReplay(w, r, tx, dispositionWrite, func() { _ = tx.Rollback(ctx) }) {
			return
		}
		if !hasDisposition && answerUnchanged(tx) {
			return
		}
	} else {
		project, err = lockRecordedIssue(ctx, tx, key)
		if err != nil {
			s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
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
	var passesOver bool
	if taskForm {
		if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if passesOver, err = daemonPassesOverOwnerPlan(ctx, tx, writer, project, key, previous, input); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !passesOver && previous != nil && previous.Source == workflowstore.PlanSourceOwner &&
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
			routing.WriteJSON(w, http.StatusOK, core.PlanRecord(*previous))
			return
		}
		if previous != nil && previous.MergeMode == workflowstore.ExplicitMerges && input.MergeMode == "" {
			core.WriteError(w, r, apicode.PlanInput, "a legacy write cannot replace the explicit merge graph")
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
		if reasons, err = refusePlanDefectsAndCancellations(ctx, tx, key, defectChecks, previous, tasks, input.Cancellations); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !graphWrite && (changesTaskPlanGraph(previous, planID, tasks) || previous != nil && previous.MergeMode != input.MergeMode) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportConflict, "the plan's dependencies changed while it was being selected"))
			return
		}
		if dependencies.Refusal != nil {
			s.WriteHandlerError(w, r, dependencies.Refusal)
			return
		}
		candidate := &workflowstore.Plan{ID: planID, Issue: key, Project: project, Document: &document, Tasks: tasks, MergeMode: input.MergeMode}
		if err := issuekit.PreparePlanDependencies(ctx, tx, writer.CallerProject, previous, candidate); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := s.bindApprovedTaskChecks(ctx, tx, writer.CallerProject, previous, candidate); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if previous.TaskForm() {
			if previous.Group != input.PlanGroup && !passesOver {
				core.WriteError(w, r, apicode.PlanInput, "the recorded plan experiment group is fixed")
				return
			}
			if previous.FixedGroup() && (hasDisposition || input.Generation == nil || *input.Generation != previous.Generation ||
				!previous.AllowsDefaultWorkText(heldAttestForms(previous.Tasks, tasks))) {
				core.WriteError(w, r, apicode.PlanInput, "the recorded plan experiment allows only the default work task's text to change")
				return
			}
		} else if input.PlanGroup == "owner-alone" && (!writer.ProvesProjectDaemon(project) ||
			input.Source == nil || *input.Source != workflowstore.PlanSourceDefault) {
			core.WriteError(w, r, apicode.RunReportForbidden, "only the issue's daemon may record its owner-alone experiment assignment")
			return
		} else if input.PlanGroup == "owner-alone" && len(tasks) == 1 {
			if err := refuseAnotherOpeningPull(ctx, tx, key, tasks[0]); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	checkAttestations := taskForm && holder.Current
	readsPrior := checkAttestations && previous.TaskForm() && !previous.FixedGroup()
	carries, err := holdsCarriedHeads(ctx, tx, key, previous)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var priorWorkflow, carried *workflowstore.TaskWorkflow
	if readsPrior || carries {
		var read *workflowstore.TaskWorkflow
		read, err = workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContext(ctx, writer.CallerProject), tx, key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if readsPrior {
			priorWorkflow = read
		}
		if carries {
			carried = read
		}
	}
	written, set, err := workflowstore.PutPlan(r.Context(), tx, workflowstore.PlanWrite{
		ID: planID, Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: document, Tasks: tasks, Group: input.PlanGroup,
		MergeMode:       input.MergeMode,
		CancelAll:       len(tasks) == 0 && len(reasons) != 0,
		PassesOverOwner: passesOver,
	}, actor, time.Now())
	var cancelledWorkers, obsoletePulls []legionkit.TaskNoticeMessage
	if err == nil && len(reasons) != 0 && len(set) != 0 {
		cancelledWorkers, obsoletePulls, err = readPlanCancellationNotices(ctx, tx, key, previous, reasons)
	}
	var selected *workflowstore.Plan
	var appended []model.Event
	if err == nil && len(set) != 0 {
		selected, appended, err = s.syncSelectedPlan(r, tx, planSelection{
			issue: key, project: project, actor: input.Actor, written: &written, previous: previous,
			taskForm: taskForm, trees: dependencies.Trees, reasons: reasons, archives: archives, pullReads: pullReads,
			carried:           carried,
			checkAttestations: checkAttestations, priorWorkflow: priorWorkflow,
			caller: writer.CallerProject, author: actor,
		}, eligibility)
	}
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		core.WriteError(w, r, apicode.PlanInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrPlanOtherIssue):
		core.WriteError(w, r, apicode.PlanOtherIssue, otherIssueText(ctx, err))
		return
	case errors.Is(err, workflowstore.ErrTaskStale):
		s.WriteHandlerError(w, r, core.ErrReportStale)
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
		s.commitPlanDisposition(w, r, tx, dispositionWrite, actor, set, record, selected, dependencies.Waiting, cancelledWorkers, obsoletePulls, appended)
		return
	}
	if len(dependencies.Waiting) != 0 && selected != nil && selected.ID == written.ID {
		s.commitPlanWithNotices(w, r, tx, actor, written, set, selected, dependencies.Waiting, appended)
		return
	}
	// A plan's plan.recorded is a record about its issue that no issue owns, so it moves no issue's sequence.
	s.commitRecordWrite(w, r, tx, set, func(changed []string) model.Event {
		return model.PlanRecorded.New(model.Event{}, actor, model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed})
	}, record, appended...)
}

type planDispositionWrite struct {
	issue, id string
	version   int
	body      []byte
}

func (s *Server) answerPlanDispositionReplay(w http.ResponseWriter, r *http.Request, q store.Queryer, sent *planDispositionWrite, release func()) bool {
	var same bool
	var record model.PlanRecord
	var eventIDs []int64
	err := q.QueryRow(r.Context(), `
		select saved.request_body - 'production_check_role' = $4::jsonb, saved.answer,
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
		routing.WriteJSON(w, http.StatusOK, record)
	}
	return true
}

func (s *Server) commitPlanDisposition(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planDispositionWrite,
	actor model.Actor, set []string, record model.PlanRecord, selected *workflowstore.Plan, waiting issuekit.RemovedTaskWaits, cancelledWorkers, obsoletePulls []legionkit.TaskNoticeMessage,
	appended []model.Event,
) {
	ctx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	event, err := s.AppendEvent(ctx, tx, model.PlanRecorded.New(model.Event{}, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workerEvents, err := legionkit.AppendTaskNoticeMessages(ctx, tx, s.Deps.Events, nil, legionkit.TaskWorkflowActor.After(actor), event.ID, cancelledWorkers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	architectEvents, err := legionkit.AppendTaskNoticeMessages(ctx, tx, s.Deps.Events, &sent.issue, legionkit.TaskWorkflowActor.After(actor), event.ID, obsoletePulls)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, actor, selected, waiting)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var committed []model.Event
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		committed = append([]model.Event{event}, workerEvents...)
		committed = append(committed, architectEvents...)
		committed = append(committed, core.AppendedEvents(notices...)...)
		committed = append(committed, appended...)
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
	s.PublishAt(ctx, ledger.CommittedAt(), committed...)
	routing.WriteJSON(w, http.StatusOK, record)
}

// refuseLegacyPlanWrite runs under the issue owner lock, before a positional plan is written. Once the
// issue's plan task holds custody or the issue selects a task plan, no positional plan is written,
// selected or not.
func (s *Server) refuseLegacyPlanWrite(r *http.Request, tx pgx.Tx, issue, project string, actor *model.Actor) error {
	managed, err := legionkit.RunsTaskWorkflow(r.Context(), tx, issue)
	if err != nil || !managed {
		return err
	}
	return s.refusePositionalPlan(r, issue, project, actor)
}

// refusePositionalPlan refuses a positional plan for an issue whose task workflow selects its plan.
// The issue's proven daemon sent plan input that cannot apply; any other writer selects no task plan.
func (s *Server) refusePositionalPlan(r *http.Request, issue, project string, actor *model.Actor) error {
	writer, err := s.RequestWriter(r, actor)
	if err != nil || !writer.ProvesProjectDaemon(project) {
		return core.Errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
	}
	return core.Errorf(apicode.PlanInput, "a positional plan cannot replace the selected task workflow of %s", issue)
}

type planSelection struct {
	issue, project    string
	actor             *model.Actor
	written           *workflowstore.Plan
	previous          *workflowstore.Plan
	taskForm          bool
	trees             *treelocks.Trees
	reasons           map[string]string
	archives          map[string]workflowstore.TaskArchive
	pullReads         taskPullReads
	carried           *workflowstore.TaskWorkflow
	checkAttestations bool
	priorWorkflow     *workflowstore.TaskWorkflow
	caller            core.ProjectTie
	author            model.Actor
}

func (s *Server) syncSelectedPlan(r *http.Request, tx pgx.Tx, write planSelection, eligibility []model.Event) (*workflowstore.Plan, []model.Event, error) {
	ctx := r.Context()
	if !write.taskForm && !write.previous.TaskForm() {
		hasSlots, err := workflowstore.HasTaskSlots(ctx, tx, write.issue)
		if err != nil || !hasSlots {
			return nil, nil, err
		}
	}
	if write.taskForm && write.trees != nil {
		if err := issuekit.AssertPlanDependencyGraph(ctx, tx, write.trees, write.written); err != nil {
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
	if write.checkAttestations {
		if err := workflowstore.ValidateArchitectPlanAttestations(write.previous, selected, write.priorWorkflow, write.reasons); err != nil {
			return nil, nil, err
		}
	}
	if err := guardRemovedTasks(ctx, tx, write.issue, write.previous, selected, write.reasons, write.archives); err != nil {
		return nil, nil, err
	}
	appended, err := bindTaskPullRequests(ctx, tx, s.Deps.Events, selected, write.pullReads)
	if err != nil {
		return nil, nil, err
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, write.issue, write.previous, selected, write.reasons); err != nil {
		return nil, nil, err
	}
	for _, notice := range eligibility {
		written, err := s.AppendEvent(ctx, tx, notice)
		if err != nil {
			return nil, nil, err
		}
		appended = append(appended, written)
	}
	settled, err := legionkit.Of(s.Server).SettleHeldCI(ctx, tx, write.issue, write.caller, write.author, "")
	if err != nil {
		return nil, nil, err
	}
	appended = append(appended, settled...)
	if write.previous.TaskForm() {
		if err := endChangedPlanApprovals(ctx, tx, write.issue, write.previous, selected, write.carried); err != nil {
			return nil, nil, err
		}
	}
	if changesTaskPlanGraph(write.previous, selected.ID, selected.Tasks) || write.previous != nil && write.previous.MergeMode != selected.MergeMode {
		if _, err := tx.Exec(ctx, `select check_states_owe($1) where exists (
			select from workflow_task_attempt_inputs where issue_key = $1)`, write.issue); err != nil {
			return nil, nil, err
		}
	}
	return selected, appended, nil
}

func (s *Server) commitPlanWithNotices(w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor,
	written workflowstore.Plan, set []string, selected *workflowstore.Plan, waiting issuekit.RemovedTaskWaits, appended []model.Event,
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
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, actor, selected, waiting)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(ctx, ledger.CommittedAt(), append(core.AppendedEvents(append([]*model.Event{planEvent}, notices...)...), appended...)...)
	routing.WriteJSON(w, http.StatusOK, record)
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
			prior.Checking() != task.Checking() || (prior.Role == workflowstore.RoleAcceptance) != (task.Role == workflowstore.RoleAcceptance) ||
			prior.Joins() != task.Joins() || prior.ProducesWork() != task.ProducesWork() ||
			prior.MergeOf != task.MergeOf || !reflect.DeepEqual(prior.Merges, task.Merges) ||
			!reflect.DeepEqual(prior.Check, task.Check) ||
			!stringSlicePointersEqual(prior.Needs, task.Needs) || !slices.Equal(prior.Attests, task.Attests) {
			return true
		}
		if task.Needs != nil {
			for _, need := range *task.Needs {
				if _, held := issuekit.HeldNeed(&prior, need); !held && workflowstore.IsQualifiedNeed(need) {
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

func (s *Server) bindPlanTaskIdentities(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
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
		tasks[i].Check = nil
		var child string
		var mergeOf string
		var check, needs, role string
		for _, attribute := range block.Attributes {
			switch attribute.Name {
			case "workspace":
				tasks[i].Workspace = new(attribute.Value)
			case "fixes_defect":
				tasks[i].FixesDefect = attribute.Value
			case "issue":
				child = strings.TrimPrefix(attribute.Value, "dispatch://")
			case "merge_of":
				mergeOf = attribute.Value
			case "needs":
				needs = attribute.Value
			case "role":
				role = attribute.Value
			case "check":
				check = attribute.Value
			}
		}
		if child != tasks[i].ChildIssue {
			return core.Errorf(apicode.PlanInput, "task %s child_issue must match the selected plan document's issue", tasks[i].ID)
		}
		if mergeOf != tasks[i].MergeOf {
			return core.Errorf(apicode.PlanInput, "task %s merge_of must match the selected plan document", tasks[i].ID)
		}
		if check != "" {
			checkRef, ok := text.CanonicalBlockRef(check)
			if !ok || checkRef.Pin != 0 || checkRef.IssueKey == "" || checkRef.ID != "verification-md" || checkRef.Block == "" {
				return core.Errorf(apicode.PlanInput, "task %s needs one qualified check reference in Verification", tasks[i].ID)
			}
			merger := ""
			for _, need := range strings.Fields(needs) {
				slug := strings.TrimPrefix(need, "#b-")
				if local, ok := text.CanonicalBlockRef(need); ok && local.Pin == 0 && local.IssueKey+"/"+local.ID == ref {
					slug = local.Block
				}
				for _, task := range tasks {
					if task.ID == slug && task.MergeOf != "" {
						if merger != "" {
							return core.Errorf(apicode.PlanInput, "task %s needs exactly one named merger for its check", tasks[i].ID)
						}
						merger = task.ID
					}
				}
			}
			tasks[i].Check = &report.PlanCheck{Reference: check, Issue: checkRef.IssueKey, Block: checkRef.Block, Merger: merger}
			tasks[i].Role = cmp.Or(tasks[i].Role, role, "reviewer")
		}
	}
	return bindPlanTaskBriefs(markdown, ref, blocks, byID, tasks)
}

func (s *Server) bindApprovedTaskChecks(ctx context.Context, q core.Queryer, caller core.ProjectTie, previous, plan *workflowstore.Plan) error {
	for i := range plan.Tasks {
		task := &plan.Tasks[i]
		check := task.Check
		if check == nil {
			continue
		}
		mergerAt := slices.IndexFunc(plan.Tasks, func(candidate workflowstore.PlanTask) bool { return candidate.ID == check.Merger })
		if plan.MergeMode != workflowstore.ExplicitMerges || mergerAt < 0 {
			return core.Errorf(apicode.PlanInput, "task %s needs a named merger for its check", task.ID)
		}
		merger := plan.Tasks[mergerAt]
		if task.PullRequest != 0 || task.Repository != "" || task.ChildIssue != "" || task.MergeOf != "" ||
			task.Merges != nil && *task.Merges {
			return core.Errorf(apicode.PlanInput, "task %s cannot assign a pull request or deliver work when it names a post-merge check", task.ID)
		}
		if slices.Contains(task.Attests, merger.MergeOf) {
			return core.Errorf(apicode.PlanInput, "task %s checks delivery after %s and cannot attest its implementation input %s", task.ID, merger.ID, merger.MergeOf)
		}
		if err := matchAuthoredCheckMerger(ctx, q, plan, task, merger); err != nil {
			return err
		}
		resolved, err := s.ResolveCheckRows(ctx, q, plan.Issue, caller, check.Reference)
		if err != nil {
			var refusal *apicode.Refused
			if errors.As(err, &refusal) && refusal.Code == apicode.UnknownCheck {
				return core.Errorf(apicode.PlanInput, "task %s names a missing or inaccessible approved Verification check", task.ID)
			}
			return err
		}
		if previous != nil && previous.ID == plan.ID && previous.Document != nil && *previous.Document == *plan.Document {
			if prior := previous.TaskByKey(task.TaskKey()); prior != nil && prior.Check != nil &&
				prior.Check.Artifact == resolved.ArtifactID && prior.Check.Reference == check.Reference && prior.Check.Merger == check.Merger {
				task.Check = prior.Check
				continue
			}
		}
		if resolved.ApprovedDocumentVersion == 0 || docs.CarriesCICheck(resolved.Attributes) ||
			checkkit.ReadsTheLiveDeploy(displaymodel.CheckBlock{Subject: resolved.Attributes.Subject, When: resolved.Attributes.When}) ||
			resolved.Attributes.When != checkkit.CheckWhenAfterMerge && resolved.Attributes.When != checkkit.CheckWhenDefaultBranch {
			return core.Errorf(apicode.PlanInput, "task %s needs an approved ordinary post-merge Verification check", task.ID)
		}
		check.Artifact = resolved.ArtifactID
		check.ApprovedVersion = resolved.ApprovedDocumentVersion
		check.BlockVersion = resolved.Version
		check.Words = resolved.SHA256
		check.Repository = resolved.Attributes.CIRepo
	}
	return nil
}

func matchAuthoredCheckMerger(ctx context.Context, q core.Queryer, plan *workflowstore.Plan, task *workflowstore.PlanTask, merger workflowstore.PlanTask) error {
	found := false
	for _, candidate := range plan.Tasks {
		direct := task.Needs != nil && slices.Contains(*task.Needs, candidate.ID) ||
			slices.ContainsFunc(task.QualifiedNeeds, func(need report.TaskNeed) bool {
				return need.Issue == plan.Issue && need.TaskKey == candidate.TaskKey()
			})
		if !direct || candidate.MergeOf == "" {
			continue
		}
		if candidate.TaskKey() != merger.TaskKey() {
			return core.Errorf(apicode.PlanInput, "task %s needs exactly one named merger for its check", task.ID)
		}
		found = true
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue == plan.Issue || need.TaskKey == "" {
			continue
		}
		outside, err := workflowstore.NewestPlan(ctx, q, need.Issue)
		if err != nil {
			return err
		}
		if candidate := outside.TaskByKey(need.TaskKey); candidate != nil && candidate.MergeOf != "" {
			return core.Errorf(apicode.PlanInput, "task %s needs exactly one named merger for its check", task.ID)
		}
	}
	if !found {
		return core.Errorf(apicode.PlanInput, "task %s must name %s in needs", task.ID, merger.ID)
	}
	return nil
}

func (s *Server) readPlanTaskBlocks(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument) (string, string, []model.ArtifactBlock, error) {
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
	_, stored, err := documentkit.Of(s.Server).LoadVersion(ctx, q, id.String(), document.Version)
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

func (s *Server) putImportedPlanText(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue, project, id string, input core.PlanRecordInput, actor model.Actor) {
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
		routing.WriteJSON(w, http.StatusOK, reply)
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
	written, set, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: held.ID, Issue: issue, Project: &project, Source: &held.Source, Generation: &held.Generation,
		Document: document, Tasks: tasks, Group: held.Group,
		MergeMode:           held.MergeMode,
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
	selected.Tasks = slices.Clone(selected.Tasks)
	if err := RedactVisiblePlanVersions(ctx, tx, []workflowstore.MadePlan{{Plan: selected}}); err != nil {
		return model.PlanRecord{}, err
	}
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

func daemonPassesOverOwnerPlan(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, project, issue string, previous *workflowstore.Plan, input core.PlanRecordInput) (bool, error) {
	if previous == nil || previous.Source != workflowstore.PlanSourceOwner || !previous.TaskForm() || previous.FixedGroup() ||
		previous.Document == nil || input.PassesOverVersion == nil || *input.PassesOverVersion != previous.Document.Version ||
		input.Generation == nil || *input.Generation != previous.Generation ||
		input.Source == nil || *input.Source != workflowstore.PlanSourceDefault || input.PlanGroup != "default" ||
		!writer.ProvesProjectDaemon(project) {
		return false, nil
	}
	if started, err := workflowstore.IssueHasTaskAttempts(ctx, tx, issue); err != nil || started {
		return false, err
	}
	steps, err := workflowstore.IssueSteps(ctx, tx, issue)
	return len(steps) == 0, err
}

func refuseAnotherOpeningPull(ctx context.Context, tx pgx.Tx, issue string, task workflowstore.PlanTask) error {
	repository, err := refs.IssueRepository(ctx, tx, issue)
	if err != nil {
		return err
	}
	opening, err := workflowstore.ReadOpeningGitHubReference(ctx, tx, issue, repository)
	if err != nil {
		return err
	}
	if pull := opening.PullRequest(); pull == nil || task.PullRequest != pull.Number || !strings.EqualFold(task.Repository, pull.Repository) {
		return core.Errorf(apicode.PlanInput, "task %s of the owner-alone plan must merge the pull request %s was opened from", task.ID, issue)
	}
	return nil
}

// readCheckDefectChecks reads the issue's checks as its verified close compares them when a task
// names a failed check result in fixes_defect: OpenCheckDefects judges such a result from them,
// and the comparison cannot run in the plan's transaction.
func (s *Server) readCheckDefectChecks(ctx context.Context, issue string, tasks []workflowstore.PlanTask) ([]displaymodel.CheckBlock, error) {
	var named []string
	for _, task := range tasks {
		if task.FixesDefect != "" && core.IsWriteID(task.FixesDefect) {
			named = append(named, task.FixesDefect)
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	var failed bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from check_results
		where check_issue_key = $1 and verdict = 'fail' and id = any($2::uuid[]))`, issue, named).Scan(&failed); err != nil || !failed {
		return nil, err
	}
	return issuekit.Of(s.Server).CheckDefectChecks(ctx, issue)
}

func refusePlanDefectsAndCancellations(
	ctx context.Context, tx pgx.Tx, issue string, defectChecks []displaymodel.CheckBlock, previous *workflowstore.Plan,
	tasks []workflowstore.PlanTask, cancellations []report.PlanTaskCancellation,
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
			checks, err := core.RetainedCheckDefects(ctx, tx, issue, unbound, true)
			if err != nil {
				return nil, err
			}
			open, err := checkkit.OpenCheckDefects(ctx, tx, issue, defectChecks, unbound, true)
			if err != nil {
				return nil, err
			}
			for _, defect := range slices.Concat(checks, open) {
				recorded = append(recorded, defect.Key)
			}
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

// RedactVisiblePlanVersions takes out of each version, in place, the references to an issue that the
// request's viewer cannot see.
func RedactVisiblePlanVersions(ctx context.Context, q store.Queryer, versions []workflowstore.MadePlan) error {
	var tasks []*workflowstore.PlanTask
	for i := range versions {
		for j := range versions[i].Plan.Tasks {
			tasks = append(tasks, &versions[i].Plan.Tasks[j])
		}
	}
	_, err := core.RedactVisiblePlanReferences(ctx, q, tasks)
	return err
}
