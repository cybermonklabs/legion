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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type planRecordInput struct {
<<<<<<< HEAD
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
||||||| merged common ancestors
<<<<<<<<< Temporary merge branch 1
	Actor         *model.Actor                `json:"actor"`
	Generation    *int64                      `json:"generation" required:"true"`
	Source        *string                     `json:"source" enum:"default,owner" required:"true"`
	ArtifactID    *string                     `json:"artifact_id"`
	Version       *int                        `json:"version"`
	Tasks         []planTaskInput             `json:"tasks" required:"true"`
	Archives      []workflowstore.TaskArchive `json:"archives,omitempty"`
	PlanGroup     string                      `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	Cancellations []planTaskCancellation      `json:"cancellations,omitempty"`
||||||||| cd97440ff9a
	Actor      *model.Actor    `json:"actor"`
	Generation *int64          `json:"generation" required:"true"`
	Source     *string         `json:"source" enum:"default,owner" required:"true"`
	ArtifactID *string         `json:"artifact_id"`
	Version    *int            `json:"version"`
	Tasks      []planTaskInput `json:"tasks" required:"true"`
=========
	Actor      *model.Actor                `json:"actor"`
	Generation *int64                      `json:"generation" required:"true"`
	Source     *string                     `json:"source" enum:"default,owner" required:"true"`
	ArtifactID *string                     `json:"artifact_id"`
	Version    *int                        `json:"version"`
	Tasks      []planTaskInput             `json:"tasks" required:"true"`
	Archives   []workflowstore.TaskArchive `json:"archives,omitempty"`
	PlanGroup  string                      `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
>>>>>>>>> Temporary merge branch 2
=======
	Actor         *model.Actor                `json:"actor"`
	Generation    *int64                      `json:"generation" required:"true"`
	Source        *string                     `json:"source" enum:"default,owner" required:"true"`
	ArtifactID    *string                     `json:"artifact_id"`
	Version       *int                        `json:"version"`
	Tasks         []planTaskInput             `json:"tasks" required:"true"`
	Archives      []workflowstore.TaskArchive `json:"archives,omitempty"`
	PlanGroup     string                      `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	Cancellations []planTaskCancellation      `json:"cancellations,omitempty"`
>>>>>>> d4c493a1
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
<<<<<<< HEAD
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
||||||| merged common ancestors
||||||||| cd97440ff9a
	ID        string                `json:"id" required:"true"`
	BlockID   string                `json:"block_id,omitempty"`
	Steps     []string              `json:"steps" required:"true"`
	Needs     *[]string             `json:"needs"`
	Attesters *[]model.PlanAttester `json:"attesters"`
=========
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
>>>>>>>>> Temporary merge branch 2
=======
>>>>>>> d4c493a1
}

func (s *server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	var input planRecordInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssuePlanFrom(w, r, input, nil)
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
	var tasks []workflowstore.PlanTask
	if input.Tasks != nil {
		tasks = make([]workflowstore.PlanTask, len(input.Tasks))
		for index, task := range input.Tasks {
			tasks[index] = task.definition()
		}
	}
	textEdit := input.PreviousVersion != nil
	hasDisposition := len(input.Cancellations) != 0 || len(input.Transfers) != 0
	if textEdit && (unchanged == nil || input.Tasks == nil || len(tasks) != 0 || len(input.Archives) != 0 ||
		hasDisposition || input.ProductionCheckRole != nil) {
		writeError(w, r, apicode.PlanInput, "an imported plan text edit can only change its document version")
		return
	}
	taskForm := !textEdit && (len(tasks) != 0 || hasDisposition) &&
		(&workflowstore.Plan{Tasks: tasks}).TaskForm()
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
		WriteJSON(w, http.StatusOK, planRecord(held))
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
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, preview)
			_ = current.TransferTaskSlotKeys(preview, input.Transfers)
		})
		graphWrite = len(input.Transfers) != 0 || changesTaskPlanGraph(current, planID, tasks)
	} else if !textEdit {
		var ok bool
		actor, key, ok = s.requireIssueDaemon(w, r, input.Actor, "a plan")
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
<<<<<<< HEAD
			current.CarryTaskSlotKeys(planID, input.Source, input.Generation, tasks)
			_ = current.TransferTaskSlotKeys(tasks, input.Transfers)
			waiting, err = planRemovalWaiters(ctx, tx, current, tasks)
			if err != nil {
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
		if err := refuseLegacyPlanWrite(ctx, tx, key); err != nil {
			s.writeHandlerError(w, r, err)
			return
||||||| merged common ancestors
			if found && unchanged(held) {
				release()
				WriteJSON(w, http.StatusOK, planRecord(held))
				return
			}
		}
	}
<<<<<<<<< Temporary merge branch 1
||||||||| cd97440ff9a

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, ok := s.lockRecordedIssue(w, r, tx, key)
	if !ok {
		return
	}
=========

	ctx := r.Context()
	var project string
	var writer issueWriter
	var archives map[string]workflowstore.TaskArchive
	taskForm := slices.ContainsFunc(input.Tasks, func(task planTaskInput) bool { return task.Role != "" })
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
		graphWrite = changesTaskPlanGraph(current, input.Tasks)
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
>>>>>>>>> Temporary merge branch 2
	var tasks []workflowstore.PlanTask
	if input.Tasks != nil {
		tasks = make([]workflowstore.PlanTask, len(input.Tasks))
		for index, task := range input.Tasks {
			tasks[index] = workflowstore.PlanTask(task)
=======
			if found && unchanged(held) {
				release()
				WriteJSON(w, http.StatusOK, planRecord(held))
				return
			}
		}
	}
	var tasks []workflowstore.PlanTask
	if input.Tasks != nil {
		tasks = make([]workflowstore.PlanTask, len(input.Tasks))
		for index, task := range input.Tasks {
			tasks[index] = workflowstore.PlanTask(task)
>>>>>>> d4c493a1
		}
	}
<<<<<<< HEAD
||||||| merged common ancestors
<<<<<<<<< Temporary merge branch 1
	document := input.document()
=======
	document := input.document()
>>>>>>> d4c493a1
	var previous *workflowstore.Plan
	var reasons map[string]string
	if taskForm {
		if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		previous, err = workflowstore.NewestPlan(ctx, tx, key)
		if err != nil {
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
			WriteJSON(w, http.StatusOK, planRecord(*previous))
			return
		}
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
			if (previous.Group == "default" || previous.Group == "owner-alone") && !samePlanTaskStructure(previous.Tasks, tasks) {
				writeError(w, r, apicode.PlanInput, "the plan experiment allows task text edits only")
				return
			}
		}
	}
	written, set, err := workflowstore.PutPlan(r.Context(), tx, workflowstore.PlanWrite{
		ID: planID, Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: document, Tasks: tasks, Group: input.PlanGroup,
		ProductionCheckRole: input.ProductionCheckRole,
		CancelAll:           len(tasks) == 0 && len(reasons) != 0,
	}, actor, time.Now())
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
	var selected *workflowstore.Plan
	var cancelledWorkers []taskNoticeMessage
	if len(reasons) != 0 && len(set) != 0 {
		cancelledWorkers, err = readPlanCancellationNotices(ctx, tx, key, previous, reasons)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if taskForm && len(set) != 0 {
		if graphWrite {
			if err := assertPlanDependencyGraph(ctx, tx, &written); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		selected, err = workflowstore.NewestPlan(ctx, tx, key)
		if err == nil && selected != nil && selected.ID == written.ID {
			err = guardRemovedTasks(ctx, tx, key, previous, selected, reasons, archives)
		}
		if err == nil && selected != nil && selected.ID == written.ID {
			err = bindTaskPullRequests(ctx, tx, s.deps.Events, selected, pullReads)
		}
		if err == nil && selected != nil && selected.ID == written.ID {
			err = workflowstore.SyncTaskPlan(ctx, tx, key, previous, selected, reasons)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	record := planRecord(written)
<<<<<<< HEAD
	if hasDisposition {
		if dispositionWrite == nil || selected == nil || selected.ID != written.ID ||
			selected.Document != nil && selected.Document.Version != dispositionWrite.version ||
||||||| merged common ancestors
<<<<<<<<< Temporary merge branch 1
	if len(reasons) > 0 {
		if selected == nil || selected.ID != written.ID || selected.Document != nil && selected.Document.Version != cancellationWrite.version ||
=======
	if len(reasons) > 0 {
		if selected == nil || selected.ID != written.ID || selected.Document != nil && selected.Document.Version != cancellationWrite.version ||
>>>>>>> d4c493a1
			previous != nil && previous.ID == selected.ID && reflect.DeepEqual(previous.Document, selected.Document) {
			writeError(w, r, apicode.PlanInput, "task dispositions require a newly selected plan version")
			return
		}
		s.commitPlanDisposition(w, r, tx, dispositionWrite, actor, set, record, selected, waiting, cancelledWorkers)
		return
	}
	if len(waiting) != 0 && selected != nil && selected.ID == written.ID {
		s.commitPlanWithNotices(w, r, tx, actor, written, set, selected, waiting)
		return
	}
	var eventIssue *string
	if taskForm {
		eventIssue = &key
	}
	s.commitRecordWrite(w, r, tx, eventIssue, actor, set, model.PlanRecordedEventType, func(changed []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed}
	}, record)
}

<<<<<<< HEAD
type planDispositionWrite struct {
||||||| merged common ancestors
<<<<<<<<< Temporary merge branch 1
type planCancellationWrite struct {
=======
type planCancellationWrite struct {
>>>>>>> d4c493a1
	issue, id string
	version   int
	body      []byte
}

<<<<<<< HEAD
func (s *server) answerPlanDispositionReplay(w http.ResponseWriter, r *http.Request, q store.Queryer, sent *planDispositionWrite, release func()) bool {
||||||| merged common ancestors
func (s *server) answerPlanCancellationReplay(w http.ResponseWriter, r *http.Request, q store.Queryer, sent *planCancellationWrite, release func()) bool {
	const query = `
		select saved->'body' = $4::jsonb, saved->'record', (saved->>'event_id')::bigint
		from workflow_nodes, lateral jsonb_extract_path(plan_cancellation_answers, $3::bigint::text) saved
		where kind = 'plan' and id = $2 and attributes->>'issue' = $1 and saved is not null`
=======
func (s *server) answerPlanCancellationReplay(w http.ResponseWriter, r *http.Request, q store.Queryer, sent *planCancellationWrite, release func()) bool {
	const query = `
		select saved.request_body = $4::jsonb, saved.answer, saved.event_id
		from workflow_plan_cancellation_answers saved
		join workflow_nodes plan on (plan.kind, plan.id) = (saved.plan_kind, saved.plan_id)
		where saved.plan_id = $2 and saved.plan_version = $3 and plan.attributes->>'issue' = $1`
>>>>>>> d4c493a1
	var same bool
	var record model.PlanRecord
	var eventIDs []int64
	err := q.QueryRow(r.Context(), `
		select saved->'body' = $4::jsonb, saved->'record',
		       coalesce(saved->'event_ids', jsonb_build_array(saved->'event_id'))
		from workflow_nodes, lateral jsonb_extract_path(plan_cancellation_answers, $3::bigint::text) saved
		where kind = 'plan' and id = $2 and attributes->>'issue' = $1 and saved is not null`, sent.issue, sent.id, sent.version, sent.body).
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

<<<<<<< HEAD
func (s *server) commitPlanDisposition(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planDispositionWrite,
	actor model.Actor, set []string, record model.PlanRecord, selected *workflowstore.Plan, waiting removedTaskWaits, cancelledWorkers []taskNoticeMessage,
) {
	ctx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	event, err := s.appendEvent(ctx, tx, issueOwner(sent.issue).event(model.PlanRecordedEventType, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
||||||| merged common ancestors
func (s *server) commitPlanCancellation(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planCancellationWrite, actor model.Actor, set []string, record model.PlanRecord) {
	ctx := r.Context()
	event, err := s.appendEvent(ctx, tx, model.Event{IssueKey: &sent.issue, Type: model.PlanRecordedEventType, Actor: actor,
		Payload: model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}})
	if err == nil {
		_, err = tx.Exec(ctx, `update workflow_nodes
			set plan_cancellation_answers = plan_cancellation_answers ||
			    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb, 'event_id', $5::bigint))
			where kind = 'plan' and id = $1`, sent.id, sent.version, sent.body, record, event.ID)
=======
func (s *server) commitPlanCancellation(w http.ResponseWriter, r *http.Request, tx pgx.Tx, sent *planCancellationWrite, actor model.Actor, set []string, record model.PlanRecord) {
	ctx := r.Context()
	event, err := s.appendEvent(ctx, tx, model.Event{IssueKey: &sent.issue, Type: model.PlanRecordedEventType, Actor: actor,
		Payload: model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}})
	if err == nil {
		_, err = tx.Exec(ctx, `insert into workflow_plan_cancellation_answers
			(plan_id, plan_version, request_body, answer, event_id)
			values ($1, $2, $3, $4, $5)`, sent.id, sent.version, sent.body, record, event.ID)
>>>>>>> d4c493a1
	}
	workerEvents, err := appendTaskNoticeMessages(ctx, tx, s.deps.Events, nil, event.ID, cancelledWorkers)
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
		committed = append(append([]model.Event{event}, workerEvents...), appendedEvents(notices...)...)
		ids := make([]int64, 0, len(committed))
		for _, written := range committed {
			ids = append(ids, written.ID)
		}
		_, err := tx.Exec(ctx, `update workflow_nodes
			set plan_cancellation_answers = plan_cancellation_answers ||
			    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb,
			        'event_id', $5::bigint, 'event_ids', to_jsonb($6::bigint[])))
			where kind = 'plan' and id = $1`, sent.id, sent.version, sent.body, record, event.ID, ids)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, committed...)
	WriteJSON(w, http.StatusOK, record)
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

func refuseLegacyPlanWrite(ctx context.Context, q queryer, issue string) error {
	managed, err := taskPlanHasCustody(ctx, q, issue)
	if err != nil {
		return err
	}
	if !managed {
		selected, err := workflowstore.NewestPlan(ctx, q, issue)
		if err != nil {
			return err
		}
		managed = selected.TaskForm()
	}
	if managed {
		return errorf(apicode.StepWriter, "the issue's current plan holder selects its task plan")
	}
	return nil
}

func (s *server) commitPlanWithNotices(w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor,
	written workflowstore.Plan, set []string, selected *workflowstore.Plan, waiting removedTaskWaits,
) {
	ctx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	record := planRecord(written)
	planEvent, err := s.queueEvent(ledger, issueOwner(written.Issue).event(model.PlanRecordedEventType, actor,
		model.PlanRecordedEventPayload{PlanRecord: record, Changed: workflowstore.RecordFields(set)}))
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
	s.publish(ctx, appendedEvents(append([]*model.Event{planEvent}, notices...)...)...)
	WriteJSON(w, http.StatusOK, record)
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

func (s *server) bindPlanTaskIdentities(ctx context.Context, q queryer, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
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
		reply, err := importedPlanTextReply(ctx, tx, *held)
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
	reply, err := importedPlanTextReply(ctx, tx, written)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.commitRecordWrite(w, r, tx, &issue, actor, set, model.PlanRecordedEventType, func(fields []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: fields}
	}, reply)
}

func importedPlanTextReply(ctx context.Context, tx pgx.Tx, selected workflowstore.Plan) (model.PlanRecord, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, selected.Issue)
	if err != nil {
		return model.PlanRecord{}, err
	}
	if workflow.Plan == nil || workflow.Plan.ID != selected.ID || workflow.Plan.Document == nil || *workflow.Plan.Document != *selected.Document {
		return model.PlanRecord{}, errReportStale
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
	record := planRecord(selected)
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

<<<<<<< HEAD
||||||| merged common ancestors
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

||||||||| cd97440ff9a
=========
func changesTaskPlanGraph(previous *workflowstore.Plan, tasks []planTaskInput) bool {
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

>>>>>>>>> Temporary merge branch 2
=======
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

>>>>>>> d4c493a1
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
	if !s.requireAuthenticated(w, r) {
		return
	}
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
