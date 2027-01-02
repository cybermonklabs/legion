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

	"github.com/sjawhar/envoy/dispatchwire/report"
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
	GrantID       string                        `json:"grantId"`
	Issue         string                        `json:"issue"`
	ArtifactID    string                        `json:"artifactId"`
	Version       int                           `json:"version"`
	Cancellations []report.PlanTaskCancellation `json:"cancellations,omitempty"`

	Transfers planDispositionList[report.PlanTaskTransfer] `json:"transfers,omitempty"`
	Archives  planDispositionList[report.TaskArchive]      `json:"archives,omitempty"`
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

const registerPlanRoute = "plan registration"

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
		field{"grantId", provenGrant(r, &req.GrantID)},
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
	artifactID := strings.ToLower(req.ArtifactID)
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	ownerRefusal := &heldAnswer{header: w.Header()}
	generation, notOwned, localOwner := s.planOwner(ownerRefusal, r, grant, req.Issue)
	writeOwnerRefusal := func() {
		w.WriteHeader(ownerRefusal.status)
		_, _ = w.Write(ownerRefusal.body.Bytes())
	}
	var outside *dispatch.WorkflowSnapshot
	if !localOwner {
		var read *dispatch.WorkflowSnapshot
		var held bool
		if ownerRefusal.status != http.StatusInternalServerError {
			read, held = s.outsidePlanSnapshot(r.Context(), req.Issue, grant)
		}
		if held {
			outside = read
		}
		// The refusal names tasks only from the snapshot that was read for the custody check:
		// where Dispatch answered no snapshot, it names the issue alone.
		if outside == nil && notOwned != nil && read != nil {
			if changed := s.planChanges(r, *read, artifactID, req.Version); len(changed) != 0 {
				notOwned.refuse(s, w, r, changed)
				return
			}
		}
		if outside == nil {
			writeOwnerRefusal()
			return
		}
	}
	approval, ok := s.documentOfIssue(w, r, artifactID, req.Issue, registerPlanRoute, req.Version)
	if !ok {
		return
	}
	if req.Version > approval.LatestVersion {
		s.writeFailure(w, r, http.StatusConflict, "VERSION_NOT_IN_DISPATCH", fmt.Sprintf(
			"Dispatch shows %s at version %d, not %d; register a version that Dispatch has", artifactID, approval.LatestVersion, req.Version))
		return
	}
	reference := dispatch.DocumentRef(req.Issue, approval.Primary, approval.Slug)
	given, blocks, ok := s.planAt(w, r, artifactID, reference, req.Version, req.Issue)
	if !ok {
		return
	}
	if given.TaskForm() || len(given.Tasks) == 0 && len(req.Cancellations) != 0 {
		s.registerTaskPlan(w, r, req, generation, grant, given, outside)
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

// planOwner answers the generation to plan and whether the grant may plan issue. Where the plan of
// issue belongs to another issue's architect, it also returns that refusal.
func (s *server) planOwner(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue string) (uint64, *planNotOwned, bool) {
	recorded, owned, err := s.ownedIssue(r.Context(), issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) {
		return 0, nil, false
	}
	if recorded != nil {
		if notOwned, owns := s.ownsPlanOf(w, r, grant, *recorded, registerPlanRoute); !owns {
			return 0, notOwned, false
		}
		var reenters bool
		err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			reenters, err = record.ReentersAtFirstStep(ctx, s.records, tx, *recorded)
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, "api: read whether a child parked at done runs again at a first step", "issue", issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read whether %s runs again at a first step", issue))
			return 0, nil, false
		}
		if reenters {
			return 0, nil, true
		}
		return recorded.Generation, nil, true
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return 0, nil, false
	}
	read := s.cachedIssueReader(registerPlanRoute)
	shown, found := read(w, r, issue)
	if !found {
		return 0, nil, false
	}
	if _, ok := s.treeChain(w, r, issue, shown, grant.Tree, read); !ok {
		return 0, nil, false
	}
	switch shown.Status {
	case "triage", "backlog", "icebox", "todo":
		return 0, nil, true
	}
	s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf(
		"%s is %s in Dispatch and the daemon holds no record of it; a plan for an issue that the daemon has not recorded is registered only while the issue is triage, backlog, icebox or todo",
		issue, shown.Status))
	return 0, nil, false
}

// TaskStopRequest is the request body sent by callers of the retired task stop route.
type TaskStopRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
}

func (s *server) removedTaskStopRoute(w http.ResponseWriter, r *http.Request) {
	var req TaskStopRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if client, ok := s.dispatch.(dispatch.TaskWorkflowClient); ok {
		if snapshot, err := client.WorkflowSnapshot(r.Context(), req.Issue); err == nil {
			for _, slot := range snapshot.Tasks {
				if slot.ID == req.Task {
					_, _ = client.CloseTaskRelease(r.Context(), req.Issue, slot.Key, dispatch.TaskReleaseClose{TeamRun: slot.TeamRun, Attempt: slot.Attempt})
				}
			}
		}
	}
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "The stop_task operation is removed. "+
		"To cancel a task in a task-form plan, remove it from the next plan version. The new version can have no tasks. "+
		"Register the new version with the removed task's ID and the reason as a cancellation. "+
		"A plan with ordered steps takes no cancellations. "+
		"To stop work in a plan with ordered steps, or all work by the issue's local team, ask an authorized person to move the issue to Backlog in Dispatch. The tasks stay in the plan.")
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
			"Dispatch serves version %d of %s as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. Nothing was recorded; register a version of the plan that is written as Markdown",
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
