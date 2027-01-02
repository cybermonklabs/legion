package issues

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/plans"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// authorizeStoredPlanEdit answers the kept answer of a text edit sent again only to a writer that may still
// make that edit. It records no session, because the edit was made before.
func (s *Server) authorizeStoredPlanEdit(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	input := core.PlanRecordInput(request.Body.(plans.PlanRecordInput))
	if input.PreviousVersion == nil {
		return stored, nil
	}
	admitted, human, err := request.Callers.Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	actor := caller
	if !human {
		if actor, err = core.SessionActorOf(ctx, s.Database(), caller, input.Actor); err != nil {
			return nil, err
		}
	}
	project, err := request.Callers.Project()
	if err != nil {
		return nil, err
	}
	writer := core.IssueWriter{Actor: actor.Recorded(), Credential: caller.Credential, Caller: caller, CallerProject: project.(core.ProjectTie)}
	key, tasks := request.PathValue("key"), input.StoreTasks()
	_, taskForm := input.PlanForm(tasks)
	if err := core.RequireTaskPlanVersion(ctx, s.Deps.Store.Pool, writer, key, core.LegionProjectOf(key), input.PlanAttempt, input.ArchitectSession, planVersionTasks(taskForm, tasks)); err != nil {
		return nil, err
	}
	return stored, nil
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

func repeatsSelectedTaskPlan(input core.PlanRecordInput, id string, tasks []workflowstore.PlanTask, held *workflowstore.Plan) bool {
	parsed, err := uuid.Parse(id)
	if err != nil || !held.TaskForm() || held.ID != parsed.String() || input.HasDisposition() {
		return false
	}
	input.Tasks = slices.Clone(input.Tasks)
	for i, bound := range tasks {
		input.Tasks[i].BlockID = bound.BlockID
		input.Tasks[i].Workspace = bound.Workspace
		input.Tasks[i].FixesDefect = bound.FixesDefect
	}
	return input.MatchesLegacyPlan(*held)
}

func (s *Server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	input, ok := r.Context().Value(core.AdmittedPlanBodyKey{}).(core.PlanRecordInput)
	if !ok {
		s.WriteHandlerError(w, r, core.ErrNoAdmittedCaller)
		return
	}
	record, err := s.writePlan(r.Context(), planPut{
		issue: r.PathValue("key"), id: r.PathValue("id"), input: input,
		writer: func(ctx context.Context) (core.IssueWriter, error) {
			return s.RequestWriter(r.WithContext(ctx), input.Actor)
		},
	})
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, record)
}

// planPut is one write of the plan id of issue. Where unchanged is nil, the write takes no text edit, and
// a task-form write is never answered as unchanged.
type planPut struct {
	issue, id string
	input     core.PlanRecordInput
	writer    func(context.Context) (core.IssueWriter, error)
	unchanged func(workflowstore.Plan) bool
}

func (s *Server) writePlan(ctx context.Context, put planPut) (model.PlanRecord, error) {
	gitHub := planGitHubReads{pulls: originalTaskPulls{}}
	return core.InWriteSchema(ctx, s.Server, func(ctx context.Context) (model.PlanRecord, error) {
		return s.writePlanInSchema(ctx, put, &gitHub)
	})
}

type planGitHubReads struct {
	checked    bool
	initial    *workflowstore.Plan
	archives   map[string]verifiedTaskArchive
	archiveErr error
	pulls      originalTaskPulls
}

func (s *Server) writePlanInSchema(ctx context.Context, put planPut, gitHub *planGitHubReads) (model.PlanRecord, error) {
	key, planID, input, unchanged := put.issue, put.id, put.input, put.unchanged
	var actor model.Actor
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
	if textEdit && (unchanged == nil || input.Tasks == nil || len(tasks) != 0 || len(input.Archives) != 0 || hasDisposition) {
		return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "an imported plan text edit can only change its document version")
	}
	if !taskForm && hasDisposition {
		return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "task dispositions go only with a plan of tasks")
	}
	var dispositionWrite *planDispositionWrite
	if id, err := uuid.Parse(planID); err == nil && taskForm {
		body := input
		body.Actor = nil
		encoded, err := json.Marshal(body)
		if err != nil {
			return model.PlanRecord{}, err
		}
		dispositionWrite = &planDispositionWrite{issue: key, id: id.String(), version: document.Version, body: encoded}
	}
	unchangedPlan := func(q core.Queryer) (model.PlanRecord, bool, error) {
		id, err := uuid.Parse(planID)
		if err != nil || taskForm && unchanged == nil {
			return model.PlanRecord{}, false, nil
		}
		held, found, err := workflowstore.PlanOfIssue(ctx, q, key, id.String())
		if err != nil || !found || held.TaskForm() != taskForm ||
			taskForm && !unchanged(held) || !taskForm && !input.MatchesLegacyPlan(held) {
			return model.PlanRecord{}, false, err
		}
		return core.PlanRecord(held), true, nil
	}
	graphWrite := false
	if taskForm || textEdit {
		var err error
		if project, err = issues.ProjectOf(ctx, s.Deps.Store.Pool, key); err != nil {
			return model.PlanRecord{}, err
		}
		writer, err = put.writer(ctx)
		if err != nil {
			return model.PlanRecord{}, err
		}
		if err := core.RequireTaskPlanVersion(ctx, s.Deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession, planVersionTasks(taskForm, tasks)); err != nil {
			return model.PlanRecord{}, err
		}
		holder, err = core.ReadTaskPlanHolder(ctx, s.Deps.Store.Pool, key)
		if err != nil {
			return model.PlanRecord{}, err
		}
		actor = writer.Actor
	}
	var defectChecks []displaymodel.CheckBlock
	if taskForm {
		var err error
		if dispositionWrite != nil && len(input.Archives) != 0 {
			if record, recorded, err := replayedPlanDisposition(ctx, s.Deps.Store.Pool, dispositionWrite, nil); recorded || err != nil {
				return record, err
			}
		}
		current, err := workflowstore.NewestPlan(ctx, s.Deps.Store.Pool, key)
		if err != nil {
			return model.PlanRecord{}, err
		}
		if !gitHub.checked {
			gitHub.checked, gitHub.initial = true, current
			gitHub.archives, gitHub.archiveErr = s.verifyTaskArchives(ctx, key, current, input.Archives)
		}
		if gitHub.archiveErr != nil {
			return model.PlanRecord{}, gitHub.archiveErr
		}
		archives = gitHub.archives
		if err := s.bindPlanTaskIdentities(ctx, s.Deps.Store.Pool, key, document, tasks); err != nil {
			return model.PlanRecord{}, err
		}
		if defectChecks, err = s.readCheckDefectChecks(ctx, key, tasks); err != nil {
			return model.PlanRecord{}, err
		}
		pullReads, pullReadErr = s.prepareTaskPullRequests(ctx, key, writer.CallerProject, current, tasks, gitHub.pulls, func(preview []workflowstore.PlanTask) {
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, preview)
			_ = current.TransferTaskSlotKeys(preview, input.Transfers)
		})
		graphWrite = len(input.Transfers) != 0 || changesTaskPlanGraph(current, planID, tasks)
	} else if !textEdit {
		var err error
		if writer, err = put.writer(ctx); err != nil {
			return model.PlanRecord{}, err
		}
		actor = writer.Actor
		if record, held, err := unchangedPlan(s.Deps.Store.Pool); held || err != nil {
			return record, err
		}
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.PlanRecord{}, err
	}
	defer tx.Rollback(ctx)
	var dependencies issuekit.PlanDependencies
	var eligibility []model.Event
	if taskForm || textEdit {
		if graphWrite {
			dependencies, err = issuekit.Of(s.Server).LockPlanDependencies(ctx, tx, issuekit.PlanLock{
				Caller: writer.CallerProject,
				Plan:   workflowstore.Plan{Issue: key, Project: project, Document: &document, Tasks: tasks},
				Carry: func(held *workflowstore.Plan, tasks []workflowstore.PlanTask) {
					held.CarryTaskSlotKeys(planID, input.Source, input.Generation, tasks)
					_ = held.TransferTaskSlotKeys(tasks, input.Transfers)
				},
			})
			if err != nil {
				return model.PlanRecord{}, err
			}
		}
		if err := pullReads.lock(ctx, tx); err != nil {
			return model.PlanRecord{}, err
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
				return model.PlanRecord{}, err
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
			return model.PlanRecord{}, err
		}
		if textEdit {
			return s.writeImportedPlanText(legionkit.TaskDependencyContext(ctx, writer.CallerProject), tx, key, project, planID, input, actor)
		}
		if dispositionWrite != nil {
			if record, recorded, err := replayedPlanDisposition(ctx, tx, dispositionWrite, func() { _ = tx.Rollback(ctx) }); recorded || err != nil {
				return record, err
			}
		}
		if !hasDisposition {
			if record, held, err := unchangedPlan(tx); held || err != nil {
				return record, err
			}
		}
	} else {
		project, err = lockRecordedIssue(ctx, tx, key)
		if err != nil {
			return model.PlanRecord{}, core.IssueNotFoundOf(err, key)
		}
		if err := refuseLegacyPlanWrite(ctx, tx, writer, key, project); err != nil {
			return model.PlanRecord{}, err
		}
	}
	previous, err := workflowstore.NewestPlan(ctx, tx, key)
	if err != nil {
		return model.PlanRecord{}, err
	}
	var reasons map[string]string
	var passesOver bool
	if taskForm {
		ownerPlan := previous != nil && previous.Source == workflowstore.PlanSourceOwner ||
			input.Source != nil && *input.Source == workflowstore.PlanSourceOwner
		if len(tasks) == 0 && len(input.Cancellations) != 0 && ownerPlan {
			documentConflict := func() *apicode.Refused {
				return core.Errorf(apicode.RunReportConflict,
					"cancellation names document %s, and the selected plan uses %s", document.ArtifactID, previous.Document.ArtifactID)
			}
			initial := gitHub.initial
			if (initial == nil) != (previous == nil) || initial != nil && (initial.ID != previous.ID ||
				initial.Generation != previous.Generation || initial.Source != previous.Source ||
				!reflect.DeepEqual(initial.Document, previous.Document)) {
				err := core.Errorf(apicode.RunReportConflict, "the selected plan changed while its cancellation was being written")
				if previous != nil && previous.Document != nil && previous.Document.ArtifactID != document.ArtifactID {
					err = documentConflict()
				}
				return model.PlanRecord{}, err
			}
			if !previous.TaskForm() || len(previous.Tasks) == 0 || previous.Source != workflowstore.PlanSourceOwner ||
				input.Source == nil || *input.Source != workflowstore.PlanSourceOwner || previous.Document == nil {
				return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "an empty cancellation requires a selected authored plan with tasks")
			}
			if previous.ID != planID || input.Generation == nil || previous.Generation != *input.Generation {
				return model.PlanRecord{}, core.ErrReportStale
			}
			if previous.Document.ArtifactID != document.ArtifactID {
				return model.PlanRecord{}, documentConflict()
			}
			if document.Version <= previous.Document.Version {
				return model.PlanRecord{}, core.Errorf(apicode.RunReportConflict,
					"cancellation document %s version %d must be newer than the selected version %d",
					document.ArtifactID, document.Version, previous.Document.Version)
			}
			if err := s.requireAuthoredCancellation(ctx, tx, key, previous, document); err != nil {
				return model.PlanRecord{}, err
			}
		} else if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			return model.PlanRecord{}, err
		}
		if passesOver, err = daemonPassesOverOwnerPlan(ctx, tx, writer, project, key, previous, input); err != nil {
			return model.PlanRecord{}, err
		}
		if !passesOver && previous != nil && previous.Source == workflowstore.PlanSourceOwner &&
			input.Source != nil && *input.Source == workflowstore.PlanSourceDefault &&
			input.Generation != nil && previous.Generation >= *input.Generation {
			if len(input.Transfers) != 0 {
				return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "task transfers require a newly selected plan version")
			}
			tasks := make([]*workflowstore.PlanTask, len(previous.Tasks))
			for i := range previous.Tasks {
				tasks[i] = &previous.Tasks[i]
			}
			if _, err := core.RedactVisiblePlanReferences(ctx, tx, tasks); err != nil {
				return model.PlanRecord{}, err
			}
			return core.PlanRecord(*previous), nil
		}
		if err := workflowstore.ValidateTaskPlanModels(tasks); err != nil && !repeatsSelectedTaskPlan(input, planID, tasks, previous) {
			return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "%s", err)
		}
		previous.CarryTaskSlotKeys(planID, input.Source, input.Generation, tasks)
		if err := previous.TransferTaskSlotKeys(tasks, input.Transfers); err != nil {
			return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "%s", err)
		}
		if pullReadErr != nil {
			return model.PlanRecord{}, pullReadErr
		}
		if reasons, err = refusePlanDefectsAndCancellations(ctx, tx, key, defectChecks, previous, tasks, input.Cancellations); err != nil {
			return model.PlanRecord{}, err
		}
		if !graphWrite && changesTaskPlanGraph(previous, planID, tasks) {
			return model.PlanRecord{}, core.Errorf(apicode.RunReportConflict, "the plan's dependencies changed while it was being selected")
		}
		if dependencies.Refusal != nil {
			return model.PlanRecord{}, dependencies.Refusal
		}
		candidate := &workflowstore.Plan{Issue: key, Project: project, Document: &document, Tasks: tasks}
		if err := issuekit.PreparePlanDependencies(ctx, tx, writer.CallerProject, previous, candidate); err != nil {
			return model.PlanRecord{}, err
		}
		if previous.TaskForm() {
			if previous.Group != input.PlanGroup && !passesOver {
				return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "the recorded plan experiment group is fixed")
			}
			if previous.FixedGroup() && (hasDisposition || input.Generation == nil || *input.Generation != previous.Generation ||
				!previous.AllowsDefaultWorkText(heldAttestForms(previous.Tasks, tasks))) {
				return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "the recorded plan experiment allows only the default work task's text to change")
			}
		} else if input.PlanGroup == "owner-alone" && (!writer.ProvesProjectDaemon(project) ||
			input.Source == nil || *input.Source != workflowstore.PlanSourceDefault) {
			return model.PlanRecord{}, apicode.Refuse(apicode.RunReportForbidden, "only the issue's daemon may record its owner-alone experiment assignment")
		} else if input.PlanGroup == "owner-alone" && len(tasks) == 1 {
			if err := refuseAnotherOpeningPull(ctx, tx, key, tasks[0]); err != nil {
				return model.PlanRecord{}, err
			}
		}
	}
	checkAttestations := taskForm && holder.Current
	checkPullBindings := len(tasks) > 1 && len(pullReads.observed) != 0
	readsPrior := previous.TaskForm() && (checkPullBindings || checkAttestations && !previous.FixedGroup())
	carries, err := holdsCarriedHeads(ctx, tx, key, previous)
	if err != nil {
		return model.PlanRecord{}, err
	}
	var priorWorkflow, carried *workflowstore.TaskWorkflow
	if readsPrior || carries {
		var read *workflowstore.TaskWorkflow
		read, err = workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContext(ctx, writer.CallerProject), tx, key)
		if err != nil {
			return model.PlanRecord{}, err
		}
		if readsPrior {
			priorWorkflow = read
		}
		if carries {
			carried = read
		}
	}
	written, set, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: planID, Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: document, Tasks: tasks, Group: input.PlanGroup,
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
		selected, appended, err = s.syncSelectedPlan(ctx, tx, planSelection{
			issue: key, project: project, writer: writer, written: &written, previous: previous,
			taskForm: taskForm, trees: dependencies.Trees, reasons: reasons, archives: archives, pullReads: pullReads,
			carried:           carried,
			checkAttestations: checkAttestations, priorWorkflow: priorWorkflow,
		}, eligibility)
	}
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "%s", err)
	case errors.Is(err, workflowstore.ErrPlanOtherIssue):
		return model.PlanRecord{}, apicode.Refuse(apicode.PlanOtherIssue, "%s", otherIssueText(ctx, err))
	case err != nil:
		return model.PlanRecord{}, err
	}
	record := core.PlanRecord(written)
	if hasDisposition {
		if dispositionWrite == nil || selected == nil || selected.ID != written.ID ||
			selected.Document != nil && selected.Document.Version != dispositionWrite.version ||
			previous != nil && previous.ID == selected.ID && reflect.DeepEqual(previous.Document, selected.Document) {
			return model.PlanRecord{}, apicode.Refuse(apicode.PlanInput, "task dispositions require a newly selected plan version")
		}
		return record, s.commitPlanDisposition(ctx, tx, dispositionWrite, actor, set, record, selected, dependencies.Waiting, cancelledWorkers, obsoletePulls, appended)
	}
	if len(dependencies.Waiting) != 0 && selected != nil && selected.ID == written.ID {
		return record, s.commitPlanWithNotices(ctx, tx, actor, record, set, selected, dependencies.Waiting, appended)
	}
	// A plan's plan.recorded is a record about its issue that no issue owns, so it moves no issue's sequence.
	return record, s.commitRecordWrite(ctx, tx, set, func(changed []string) model.Event {
		return model.PlanRecorded.New(model.Event{}, actor, model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed})
	}, appended...)
}

type planDispositionWrite struct {
	issue, id string
	version   int
	body      []byte
}

func replayedPlanDisposition(ctx context.Context, q store.Queryer, sent *planDispositionWrite, release func()) (model.PlanRecord, bool, error) {
	var same bool
	var record model.PlanRecord
	var eventIDs []int64
	err := q.QueryRow(ctx, `
		select saved.request_body - 'production_check_role' = $4::jsonb, saved.answer,
		       coalesce(nullif(saved.event_ids, '{}'::bigint[]), array[saved.event_id])
		from workflow_plan_cancellation_answers saved
		join workflow_nodes plan on (plan.kind, plan.id) = (saved.plan_kind, saved.plan_id)
		where saved.plan_id = $2 and saved.plan_version = $3 and plan.attributes->>'issue' = $1`, sent.issue, sent.id, sent.version, sent.body).
		Scan(&same, &record, &eventIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.PlanRecord{}, false, nil
	}
	if release != nil {
		release()
	}
	if err != nil {
		return model.PlanRecord{}, false, err
	}
	if !same {
		return model.PlanRecord{}, false, apicode.Refuse(apicode.PlanInput, "this plan version already recorded a different disposition write")
	}
	for _, eventID := range eventIDs {
		events.ObserveCommittedID(ctx, eventID)
	}
	return record, true, nil
}

func (s *Server) commitPlanDisposition(ctx context.Context, tx pgx.Tx, sent *planDispositionWrite,
	actor model.Actor, set []string, record model.PlanRecord, selected *workflowstore.Plan, waiting issuekit.RemovedTaskWaits, cancelledWorkers, obsoletePulls []legionkit.TaskNoticeMessage,
	appended []model.Event,
) error {
	ctx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	event, err := s.AppendEvent(ctx, tx, model.PlanRecorded.New(model.Event{}, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
	if err != nil {
		return err
	}
	workerEvents, err := legionkit.AppendTaskNoticeMessages(ctx, tx, s.Deps.Events, nil, legionkit.TaskWorkflowActor.After(actor), event.ID, cancelledWorkers)
	if err != nil {
		return err
	}
	architectEvents, err := legionkit.AppendTaskNoticeMessages(ctx, tx, s.Deps.Events, &sent.issue, legionkit.TaskWorkflowActor.After(actor), event.ID, obsoletePulls)
	if err != nil {
		return err
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, actor, selected, waiting)
	if err != nil {
		return err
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
		return err
	}
	s.PublishAt(ctx, ledger.CommittedAt(), committed...)
	return nil
}

// refuseLegacyPlanWrite runs under the issue owner lock, before a positional plan is written. Once the
// issue's plan task holds custody or the issue selects a task plan, no positional plan is written,
// selected or not.
func refuseLegacyPlanWrite(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, issue, project string) error {
	managed, err := legionkit.RunsTaskWorkflow(ctx, tx, issue)
	if err != nil || !managed {
		return err
	}
	return positionalPlanRefusal(writer, issue, project)
}

// positionalPlanRefusal is the refusal of a positional plan for an issue whose task workflow selects its
// plan. The issue's proven daemon sent plan input that cannot apply; any other writer selects no task plan.
func positionalPlanRefusal(writer core.IssueWriter, issue, project string) error {
	if !writer.ProvesProjectDaemon(project) {
		return core.Errorf(apicode.StepWriter, "the issue's proven daemon selects its task plan")
	}
	return core.Errorf(apicode.PlanInput, "a positional plan cannot replace the selected task workflow of %s", issue)
}

type planSelection struct {
	issue, project    string
	writer            core.IssueWriter
	written           *workflowstore.Plan
	previous          *workflowstore.Plan
	taskForm          bool
	trees             *treelocks.Trees
	reasons           map[string]string
	archives          map[string]verifiedTaskArchive
	pullReads         taskPullReads
	carried           *workflowstore.TaskWorkflow
	checkAttestations bool
	priorWorkflow     *workflowstore.TaskWorkflow
}

func (s *Server) syncSelectedPlan(ctx context.Context, tx pgx.Tx, write planSelection, eligibility []model.Event) (*workflowstore.Plan, []model.Event, error) {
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
		return nil, nil, positionalPlanRefusal(write.writer, write.issue, write.project)
	}
	if write.checkAttestations {
		if err := workflowstore.ValidateArchitectPlanAttestations(write.previous, selected, write.priorWorkflow, write.reasons); err != nil {
			return nil, nil, err
		}
	}
	if err := guardRemovedTasks(ctx, tx, write.issue, write.previous, selected, write.reasons, write.archives, write.pullReads.removed); err != nil {
		return nil, nil, err
	}
	appended, err := bindTaskPullRequests(ctx, tx, s.Deps.Events, selected, write.pullReads)
	if err != nil {
		return nil, nil, err
	}
	if err := workflowstore.ValidateSavedTaskPullBindings(ctx, tx, write.previous, selected, write.priorWorkflow); err != nil {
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
	settled, err := legionkit.Of(s.Server).SettleHeldCI(ctx, tx, write.issue, write.writer.CallerProject, write.writer.Actor, "")
	if err != nil {
		return nil, nil, err
	}
	appended = append(appended, settled...)
	if write.previous.TaskForm() {
		if err := endChangedPlanApprovals(ctx, tx, write.issue, write.previous, selected, write.carried); err != nil {
			return nil, nil, err
		}
	}
	if changesTaskPlanGraph(write.previous, selected.ID, selected.Tasks) {
		if _, err := tx.Exec(ctx, `select check_states_owe($1) where exists (
			select from workflow_task_attempt_inputs where issue_key = $1)`, write.issue); err != nil {
			return nil, nil, err
		}
	}
	return selected, appended, nil
}

func (s *Server) commitPlanWithNotices(ctx context.Context, tx pgx.Tx, actor model.Actor,
	record model.PlanRecord, set []string, selected *workflowstore.Plan, waiting issuekit.RemovedTaskWaits, appended []model.Event,
) error {
	ctx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	planEvent, err := s.QueueEvent(ledger, model.PlanRecorded.New(model.Event{}, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
	if err != nil {
		return err
	}
	notices, err := s.queueRemovedPlanTaskNotices(ctx, tx, ledger, actor, selected, waiting)
	if err != nil {
		return err
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	s.PublishAt(ctx, ledger.CommittedAt(), append(core.AppendedEvents(append([]*model.Event{planEvent}, notices...)...), appended...)...)
	return nil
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
			prior.Joins() != task.Joins() || prior.HasProducerRole() != task.HasProducerRole() ||
			!reflect.DeepEqual(prior.Merges, task.Merges) ||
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

//carry:part plan_document.go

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
	if err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerJudgesChecks, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select 1 from check_results
			where check_issue_key = $1 and verdict = 'fail' and id = any($2::uuid[]))`, issue, named).Scan(&failed)
	}); err != nil || !failed {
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
