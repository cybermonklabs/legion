package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type PlanRegisterRequest struct {
	GrantID       string                          `json:"grantId"`
	Issue         string                          `json:"issue"`
	ArtifactID    string                          `json:"artifactId"`
	Version       int                             `json:"version"`
	Tasks         planTaskList                    `json:"tasks,omitempty"`
	Cancellations []dispatch.PlanTaskCancellation `json:"cancellations,omitempty"`

	Transfers planDispositionList[dispatch.PlanTaskTransfer] `json:"transfers,omitempty"`
	Archives  planDispositionList[dispatch.PlanTaskArchive]  `json:"archives,omitempty"`
}

type planDispositionList[T any] []T

func (list *planDispositionList[T]) UnmarshalJSON(encoded []byte) error {
	if string(encoded) == "null" {
		return errors.New("plan disposition must be an array")
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*[]T)(list))
}

type planTaskList []PlanTaskRequest

func (list *planTaskList) UnmarshalJSON(encoded []byte) error {
	if bytes.Equal(encoded, []byte("null")) {
		return errors.New("tasks must be an array")
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*[]PlanTaskRequest)(list)); err != nil {
		return err
	}
	for _, task := range *list {
		if task.Needs == nil {
			return fmt.Errorf("task %q must give needs as an array", task.ID)
		}
	}
	return nil
}

type PlanTaskRequest struct {
	ID          string   `json:"id"`
	Role        string   `json:"role"`
	Agent       string   `json:"agent,omitempty"`
	Model       string   `json:"model,omitempty"`
	Needs       []string `json:"needs"`
	Attests     []string `json:"attests,omitempty"`
	Workspace   *string  `json:"workspace,omitempty"`
	Merges      *bool    `json:"merges,omitempty"`
	PullRequest string   `json:"pullRequest,omitempty"`
	Issue       string   `json:"issue,omitempty"`
}

type PlanRegisterResponse struct {
	Plan RegisteredPlan `json:"plan"`
}

type RegisteredPlan struct {
	Version  int                 `json:"version"`
	Added    *[]string           `json:"added,omitempty"`
	Tasks    []RegisteredTask    `json:"tasks"`
	Attempts []RegisteredAttempt `json:"attempts,omitempty"`
}

type RegisteredAttempt struct {
	Task    string `json:"task"`
	TaskKey string `json:"task_key"`
	Attempt string `json:"attempt"`
	State   string `json:"state"`
}

type RegisteredTask struct {
	ID      string        `json:"id"`
	Role    string        `json:"role,omitempty"`
	Agent   string        `json:"agent,omitempty"`
	Model   string        `json:"model,omitempty"`
	Steps   []string      `json:"steps"`
	Needs   *[]string     `json:"needs,omitempty"`
	Running []RunningStep `json:"running,omitempty"`
}

type RunningStep struct {
	Kind  string `json:"kind"`
	Place int    `json:"place"`
	Role  string `json:"role"`
}

type PlanRefusal struct {
	Failure
	Reasons []PlanReason `json:"reasons"`
}

type PlanReason struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
}

const registerPlanRoute = "register_plan"

const OwnerPlanContract = 219

func (s *server) writeRefusal(w http.ResponseWriter, r *http.Request, refusal *intake.Refusal) {
	if refusal.Reasons == nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if noter, ok := w.(refusalNoter); ok {
		noter.noteRefusal(refusal.Code)
	}
	reasons := make([]PlanReason, len(refusal.Reasons))
	for i, reason := range refusal.Reasons {
		reasons[i] = PlanReason{Task: reason.Task, Reason: reason.Reason}
	}
	s.writeAnswer(w, r, AnswerRefusal, refusal.Status, PlanRefusal{
		Failure: Failure{Code: refusal.Code, Error: redact.URLCredentials(refusal.Message)},
		Reasons: reasons,
	})
}

func (s *server) registerPlan(w http.ResponseWriter, r *http.Request) {
	var req PlanRegisterRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID},
		field{"issue", req.Issue},
		field{"artifactId", req.ArtifactID},
	) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	if !validUUID(req.ArtifactID) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ARTIFACT_ID", "artifactId must be a UUID")
		return
	}
	if req.Version < 1 {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_VERSION", "version must be positive")
		return
	}
	if req.Tasks != nil && len(req.Tasks) == 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_TASKS", "tasks must contain at least one runnable task")
		return
	}
	req.ArtifactID = strings.ToLower(req.ArtifactID)
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	ownerRefusal := &heldAnswer{header: w.Header()}
	generation, localOwner := s.planOwner(ownerRefusal, r, grant, req.Issue)
	writeOwnerRefusal := func() {
		w.WriteHeader(ownerRefusal.status)
		_, _ = w.Write(ownerRefusal.body.Bytes())
	}
	var outside *dispatch.WorkflowSnapshot
	if !localOwner {
		if ownerRefusal.status != http.StatusInternalServerError {
			outside = s.outsidePlanSnapshot(r.Context(), req.Issue, grant)
		}
		if outside == nil {
			writeOwnerRefusal()
			return
		}
	}
	if req.Tasks != nil {
		s.registerTaskPlan(w, r, req, generation, grant, nil, outside)
		return
	}
	approval, ok := s.documentOfIssue(w, r, req.ArtifactID, req.Issue, registerPlanRoute, req.Version)
	if !ok {
		return
	}
	if req.Version > approval.LatestVersion {
		s.writeFailure(w, r, http.StatusConflict, "VERSION_NOT_IN_DISPATCH", fmt.Sprintf(
			"Dispatch shows %s at version %d, not %d; give register_plan a version that Dispatch has", req.ArtifactID, approval.LatestVersion, req.Version))
		return
	}
	reference := dispatch.DocumentRef(req.Issue, approval.Primary, approval.Slug)
	given, blocks, ok := s.planAt(w, r, req.ArtifactID, reference, req.Version, req.Issue)
	if !ok {
		return
	}
	if given.TaskForm() {
		s.registerTaskPlan(w, r, req, generation, grant, &given, outside)
		return
	}
	if !localOwner {
		writeOwnerRefusal()
		return
	}
	if len(req.Cancellations) != 0 {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Task cancellations require a task-form plan."}}))
		return
	}
	if req.Transfers != nil || req.Archives != nil {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Task transfers and archives require a task-form plan."}}))
		return
	}
	s.readImportedPlan(w, r, req.Issue, generation, grant, given, blocks)
}

func filePinned(recorded, blocks []plan.PlanRole) map[string]plan.PlanRole {
	if len(recorded) == 0 {
		return nil
	}
	blockNames := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		blockNames[block.Name] = true
	}
	var pinned map[string]plan.PlanRole
	for _, role := range recorded {
		if blockNames[role.Name] {
			continue
		}
		if pinned == nil {
			pinned = make(map[string]plan.PlanRole)
		}
		pinned[role.Name] = role
	}
	return pinned
}

func (s *server) planOwner(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue string) (uint64, bool) {
	recorded, owned, err := s.ownedIssue(r.Context(), issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) {
		return 0, false
	}
	if recorded != nil {
		var reenters bool
		err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			reenters, err = record.ReentersAtFirstStep(ctx, s.records, tx, *recorded)
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, "api: read whether a child parked at done runs again at a first step", "issue", issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read whether %s runs again at a first step", issue))
			return 0, false
		}
		if reenters {
			return 0, true
		}
		return recorded.Generation, true
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return 0, false
	}
	read := s.cachedIssueReader(registerPlanRoute)
	shown, found := read(w, r, issue)
	if !found {
		return 0, false
	}
	if _, ok := s.treeChain(w, r, issue, shown, grant.Tree, read); !ok {
		return 0, false
	}
	switch shown.Status {
	case "triage", "backlog", "icebox", "todo":
		return 0, true
	}
	s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf(
		"%s is %s in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo",
		issue, shown.Status))
	return 0, false
}

type TaskStopRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
}

func (s *server) stopTask(w http.ResponseWriter, r *http.Request) {
	var req TaskStopRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID},
		field{"issue", req.Issue},
		field{"task", req.Task},
	) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	grant, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
	if !ok {
		return
	}
	unlock := s.issueLocks.Lock(req.Issue)
	defer unlock()
	if s.stopSelectedTask(w, r, req, grant) {
		return
	}
	answer := &heldAnswer{header: w.Header()}
	s.applyFact(answer, r, requestFactID("tasks/stop"), intake.TaskStopped{Issue: req.Issue, Task: req.Task, By: grant.Claim, Generation: recorded.Generation}, EmptyResponse{})
	if answer.status < 400 {
		if err := s.cancelTaskReports(r.Context(), req.Issue, req.Task); err != nil {
			s.logRequestFailure(r, err, "api: retire the stopped task's report launch", "issue", req.Issue, "task", req.Task)
			w.Header().Set("Legion-Task-Stop-Warning", "The task stopped. The daemon will retry retiring its report launch in Dispatch.")
		}
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body.Bytes())
}

func (s *server) stopSelectedTask(w http.ResponseWriter, r *http.Request, req TaskStopRequest, grant credential.Grant) bool {
	client, ok := s.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return false
	}
	ctx := r.Context()
	snapshot, err := client.WorkflowSnapshot(ctx, req.Issue)
	if dispatch.NoRoute(err) {
		return false
	}
	if dispatch.Missing(err) {
		s.writeRefusal(w, r, intake.TaskNotFound(req.Issue, req.Task, nil))
		return true
	}
	if err != nil || snapshot.Issue != req.Issue || snapshot.Project != s.dispatchProject {
		s.refuseDispatchRead(w, r, req.Issue, "stop_task", err)
		return true
	}
	if snapshot.Plan == nil {
		s.writeRefusal(w, r, intake.TaskNotFound(req.Issue, req.Task, nil))
		return true
	}
	var tasks []string
	for _, slot := range snapshot.Tasks {
		if slot.Cancelled {
			continue
		}
		tasks = append(tasks, slot.ID)
		if slot.ID != req.Task {
			continue
		}
		recorded, owned, err := s.ownedIssue(ctx, req.Issue, grant.Claim)
		if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) {
			return true
		}
		if _, ok := s.claimHolds(grant); !ok {
			s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
			return true
		}
		closed, err := client.CloseTaskRelease(ctx, req.Issue, slot.Key, dispatch.TaskReleaseClose{
			TeamRun: slot.TeamRun, Attempt: slot.Attempt,
		})
		var refusal *dispatch.Error
		switch {
		case dispatch.Missing(err):
			s.writeRefusal(w, r, intake.TaskNotFound(req.Issue, req.Task, nil))
		case errors.As(err, &refusal) && (refusal.Status == http.StatusForbidden || refusal.Status == http.StatusConflict):
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		case err != nil || closed.ClosedAt == nil:
			s.logRequestFailure(r, err, "api: Dispatch did not confirm stopping the selected task", "issue", req.Issue, "task", slot.Key)
			s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "Dispatch did not confirm the task stop")
		default:
			s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
		}
		return true
	}
	s.writeRefusal(w, r, intake.TaskNotFound(req.Issue, req.Task, tasks))
	return true
}

func (s *server) planAt(w http.ResponseWriter, r *http.Request, artifactID, reference string, version int, issue string) (plan.Plan, []dispatch.DocumentBlock, bool) {
	document, err := s.dispatch.PlanDocument(r.Context(), artifactID, version)
	switch {
	case errors.Is(err, dispatch.ErrNoBlocks):
		s.writeFailure(w, r, http.StatusBadGateway, "PLAN_UNREADABLE", fmt.Sprintf(
			"Dispatch gave version %d of %s without its blocks, so Legion cannot read a plan from it: that Dispatch predates the plan's blocks. Nothing was recorded; give the plan again once Dispatch is upgraded",
			version, artifactID))
		return plan.Plan{}, nil, false
	case dispatch.Missing(err), err == nil && document.IssueKey != issue:
		s.writeFailure(w, r, http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE", fmt.Sprintf("%s is not a document of %s", artifactID, issue))
		return plan.Plan{}, nil, false
	case errors.Is(err, dispatch.ErrStoredFile):
		s.writeFailure(w, r, http.StatusConflict, "PLAN_VERSION_STORED_FILE", fmt.Sprintf(
			"Dispatch serves version %d of %s as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. Nothing was recorded; give register_plan a version of the plan written as Markdown",
			version, artifactID))
		return plan.Plan{}, nil, false
	case err != nil:
		s.refuseDispatchRead(w, r, fmt.Sprintf("%s at version %d", artifactID, version), registerPlanRoute, err,
			slog.String("artifact", artifactID), slog.Int("version", version))
		return plan.Plan{}, nil, false
	}
	blocks := make([]plan.Block, len(document.Blocks))
	for i, block := range document.Blocks {
		blocks[i] = plan.Block(block)
	}
	given, err := plan.FromBlocks(artifactID, reference, version, blocks)
	if err != nil {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: err.Error() + "."}}))
		return plan.Plan{}, nil, false
	}
	return given, document.Blocks, true
}

func registeredPlan(given plan.Plan, running []record.RunningStep, added []string) RegisteredPlan {
	tasks := make([]RegisteredTask, len(given.Tasks))
	for i, task := range given.Tasks {
		needs := task.Needs
		if needs == nil {
			needs = []string{}
		}
		tasks[i] = RegisteredTask{ID: task.ID, Steps: plan.Words(task.Steps), Needs: &needs}
		for _, step := range running {
			if step.Task == task.ID {
				tasks[i].Running = append(tasks[i].Running, RunningStep{Kind: step.Place.Kind, Place: step.Place.Position, Role: string(step.Role)})
			}
		}
	}
	if added == nil {
		added = []string{}
	}
	return RegisteredPlan{Version: given.Version, Added: &added, Tasks: tasks}
}
