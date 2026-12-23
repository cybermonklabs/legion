package api

import (
	"context"
	"errors"
	"fmt"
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

// PlanRegisterRequest is register_plan: the owner of an issue, an architect of the issue's tree,
// gives Legion the plan in one version of a document of the issue.
type PlanRegisterRequest struct {
	GrantID    string `json:"grantId"`
	Issue      string `json:"issue"`
	ArtifactID string `json:"artifactId"`
	Version    int    `json:"version"`
}

// PlanRegisterResponse is the plan register_plan took: the version given, the tasks it added and
// each of its tasks.
type PlanRegisterResponse struct {
	Plan RegisteredPlan `json:"plan"`
}

// RegisteredPlan is one version of a plan as register_plan read it. Added is the ids of the tasks
// the version adds over the version in force, in the plan's order, as the workflow recorded them
// on the version when it took it (record.PlanVersion.Added): every task of a generation's first
// version, [] for a version that changes or keeps each task it gives, never null; a task it
// removes is in no list of the answer. The route reads it from the store once the fact is taken
// (takenAt, record.Store.PlanAdded), so a registration of the version in force given again, which
// the workflow answers as taken, writing no version and only adding its giver (workflow's
// addGiver), is answered what its first take recorded; a version below it is refused
// (intake.PlanVersionOld). Added arrived at severalTasksContract, and a caller below it is served
// none (shaping.go's withoutNeedsOrAdded).
type RegisteredPlan struct {
	Version int              `json:"version"`
	Added   *[]string        `json:"added,omitempty"`
	Tasks   []RegisteredTask `json:"tasks"`
}

// RegisteredTask is one task of a plan register_plan took: its id, the steps its block names, each
// as the plan writes them (`role` or `role:key`), and the tasks it needs, each by its id as
// register_plan resolved it (plan.FromBlocks). A task whose block names no steps has no step
// here, never null: it runs the project's default steps, which the workflow reads when the task's
// work starts, so the answer names none rather than guessing what the project will run then. A
// task that needs none has [] here, never null; Needs arrived at severalTasksContract, and a
// caller below it is served none (shaping.go's withoutNeedsOrAdded). Running is the act the task
// stands at once the version is taken (RunningStep), a list of one entry, and is left out for a
// task that does not run: one that waits, is stopped or is done. It arrived at
// runningStepContract.
type RegisteredTask struct {
	ID      string        `json:"id"`
	Steps   []string      `json:"steps"`
	Needs   *[]string     `json:"needs,omitempty"`
	Running []RunningStep `json:"running,omitempty"`
}

// RunningStep is the act a running task stands at once register_plan took the version, as the
// record holds it when the route reads it then (takenAt, record.StoredPlan.Running): its kind,
// `step`, `retro` or `merge`, its place, from 1 for a step of the task and 0 for the retro and the
// merge, and the role whose agent works it. A later version takes a running task whose text alone
// it changes, and the agent at work reads no new start of that task, so this is the agent the
// owner sends a message to for a decision about the act that runs now. Every later start of the
// task reads the new text.
type RunningStep struct {
	Kind  string `json:"kind"`
	Place int    `json:"place"`
	Role  string `json:"role"`
}

// PlanRefusal is the answer to a plan whose content Legion does not take, 409 PLAN_REFUSED: the
// code and the sentence every refusal carries (Failure), and one reason for each cause, the first
// plan.MostReasons of each kind of cause and one more that counts the rest of that kind
// (plan.Supported and plan.Validate, intake.PlanRefused). Every other plan of an issue whose
// experiment's group runs the project's default steps, which takes only a version that changes
// nothing but the text of its running task default, is no such answer: it is the workflow's 409
// PLAN_NOT_TAKEN (intake.PlanNotTaken), a Failure with no reasons. `reasons` arrived with
// register_plan at OwnerPlanContract, and a caller below it is served the Failure alone
// (shaping.go's refusal row), as a PauseFailure is below pauseContract.
type PlanRefusal struct {
	Failure
	Reasons []PlanReason `json:"reasons"`
}

// PlanReason is one cause of a refused plan: the task it names, "" for a cause of the whole plan.
type PlanReason struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
}

const registerPlanRoute = "register_plan"

// OwnerPlanContract is the daemon contract that added the owner's plan (version.go's 219): the
// routes register_plan and stop_task with register_plan's answer (answers.go's
// AnswerPlanRegister) and the `reasons` of its refusal (PlanRefusal), a failed step's returnTo on
// handoff_complete, the hold reasons task-stopped and children of an issue's holdReason, and the
// words of those two holds in `admission.held` (children_before_retro and task_stopped). The
// declared table records the four values at it (answers.go's holdReasons and heldReasons), and
// the value strips hold each back from a caller below it (shaping.go's valueStrips).
//
// It is a literal of its own and never DaemonAPIVersion: the number a later contract takes moves
// that constant, and the contract these keys and values arrived at stays where it is. It moves
// only with this change's own number. It is a number of SupportedContracts, which names the
// constant rather than its number for that reason.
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
	artifactID := strings.ToLower(req.ArtifactID)
	grant, generation, adopting, ok := s.planOwner(w, r, req.GrantID, req.Issue)
	if !ok {
		return
	}
	approval, ok := s.documentOfIssue(w, r, artifactID, req.Issue, registerPlanRoute)
	if !ok {
		return
	}
	if req.Version > approval.LatestVersion {
		s.writeFailure(w, r, http.StatusConflict, "VERSION_NOT_IN_DISPATCH", fmt.Sprintf(
			"Dispatch shows %s at version %d, not %d; give register_plan a version that Dispatch has", artifactID, approval.LatestVersion, req.Version))
		return
	}
	reference := dispatch.DocumentRef(req.Issue, approval.Primary, approval.Slug)
	given, ok := s.planAt(w, r, artifactID, reference, req.Version, req.Issue)
	if !ok {
		return
	}
	held, pinned, ok := s.heldAt(w, r, req.Issue, generation, given, reference)
	if !ok {
		return
	}
	given, unread := withPinnedRoles(given, pinned)
	if s.repositoryRoles == nil {
		unread = nil
	}
	unreadJudged := s.deployment
	unreadJudged.Unread = unread
	if refusals := plan.Refusals(given, unreadJudged); len(refusals) > 0 {
		s.writeRefusal(w, r, intake.PlanRefused(refusals))
		return
	}
	if len(unread) != 0 {
		var roleFiles []plan.Refusal
		var unresolved []string
		given, roleFiles, unresolved, ok = s.withRepositoryRoles(w, r, req.Issue, given, unread)
		if !ok {
			return
		}
		readJudged := s.deployment
		readJudged.Unread = unresolved
		if refusals := plan.Refusals(given, readJudged, roleFiles...); len(refusals) > 0 {
			s.writeRefusal(w, r, intake.PlanRefused(refusals))
			return
		}
	}
	if !s.factTaken(w, r, fmt.Sprintf("plan:%s:%d:%s:%d", req.Issue, generation, artifactID, req.Version),
		intake.PlanGiven{Issue: req.Issue, Generation: generation, Plan: given, GivenBy: grant.Claim, Held: held, Adopting: adopting}) {
		return
	}
	running, added, err := s.takenAt(r.Context(), req.Issue, generation, artifactID, req.Version)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"Legion took version %d of the plan, but could not read what it added and where its tasks stand; give register_plan the same version again to read them", req.Version))
		return
	}
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registeredPlan(given, running, added)})
}

func withPinnedRoles(given plan.Plan, pinned map[string]plan.PlanRole) (plan.Plan, []string) {
	defined := make(map[string]bool, len(given.Roles))
	for _, role := range given.Roles {
		defined[role.Name] = true
	}
	var unread []string
	for _, task := range given.Tasks {
		for _, step := range task.Steps {
			if defined[step.Role] || plan.IsLegionName(step.Role) {
				continue
			}
			defined[step.Role] = true
			if role, ok := pinned[step.Role]; ok {
				given.Roles = append(given.Roles, role)
				continue
			}
			unread = append(unread, step.Role)
		}
	}
	return given, unread
}

func (s *server) withRepositoryRoles(w http.ResponseWriter, r *http.Request, issue string, given plan.Plan, names []string) (plan.Plan, []plan.Refusal, []string, bool) {
	roles, refused, err := s.repositoryRoles(r.Context(), issue, names)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the role files of an issue's repository", "issue", issue, "roles", names)
		s.writeFailure(w, r, http.StatusBadGateway, "REPOSITORY_READ_FAILED", fmt.Sprintf(
			"could not read the role files of %s's repository (%v); nothing was recorded: retry register_plan", issue, err))
		return plan.Plan{}, nil, nil, false
	}
	var roleFiles []plan.Refusal
	var unresolved []string
	for _, name := range names {
		if refusal, ok := refused[name]; ok {
			roleFiles = append(roleFiles, refusal)
			unresolved = append(unresolved, name)
		}
	}
	given.Roles = append(given.Roles, roles...)
	return given, roleFiles, unresolved, true
}

func (s *server) heldAt(w http.ResponseWriter, r *http.Request, issue string, generation uint64, given plan.Plan, reference string) (intake.HeldPlan, map[string]plan.PlanRole, bool) {
	stored, err := s.planInForce(r.Context(), issue, generation)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"Legion could not read the plan in force of %s, which a later version is compared with; nothing was recorded. Give register_plan the same version again", issue))
		return intake.HeldPlan{}, nil, false
	}
	if stored == nil || stored.Version.ArtifactID == "" {
		return intake.HeldPlan{}, nil, true
	}
	inForce := stored.Version
	held := intake.HeldPlan{ArtifactID: inForce.ArtifactID, Version: inForce.Version}
	switch {
	case inForce.ArtifactID != given.ArtifactID || inForce.Version > given.Version:
		return held, nil, true
	case inForce.Version == given.Version:
		return held, filePinned(record.PlanRoles(stored.Roles), given.Roles), true
	}
	read, ok := s.planAt(w, r, inForce.ArtifactID, reference, inForce.Version, issue)
	if !ok {
		return intake.HeldPlan{}, nil, false
	}
	return intake.HeldPlanOf(read), filePinned(record.PlanRoles(stored.Roles), read.Roles), true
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

func (s *server) planInForce(ctx context.Context, issue string, generation uint64) (*record.StoredPlan, error) {
	if s.pool == nil || s.records == nil {
		return nil, errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read the plan in force of "+issue,
		func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
			return s.records.Plan(ctx, tx, issue, generation)
		})
}

func (s *server) takenAt(ctx context.Context, issue string, generation uint64, artifactID string, version int) ([]record.RunningStep, []string, error) {
	if s.pool == nil || s.records == nil {
		return nil, nil, errors.New("record dependencies are unavailable")
	}
	var running []record.RunningStep
	var added []string
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if added, err = s.records.PlanAdded(ctx, tx, issue, generation, artifactID, version); err != nil {
			return err
		}
		stored, err := s.records.Plan(ctx, tx, issue, generation)
		if err != nil || stored == nil {
			return err
		}
		running, err = stored.Running()
		return err
	})
	return running, added, err
}

func (s *server) planOwner(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, uint64, string, bool) {
	grant, ok := s.architectGrant(w, r, grantID)
	if !ok {
		return credential.Grant{}, 0, "", false
	}
	recorded, owned, err := s.ownedIssue(r.Context(), issue, grant.Claim)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read issue tree membership")
		return credential.Grant{}, 0, "", false
	}
	if recorded != nil && owned {
		var reenters bool
		err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			reenters, err = record.ReentersAtFirstStep(ctx, s.records, tx, *recorded)
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, "api: read whether a child parked at done runs again at a first step", "issue", issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read whether %s runs again at a first step", issue))
			return credential.Grant{}, 0, "", false
		}
		if reenters {
			return grant, 0, "", true
		}
		return grant, recorded.Generation, "", true
	}
	if recorded != nil {
		if s.releaseWouldTake(w, r, grant, issue) {
			return grant, 0, grant.Tree, true
		}
		return credential.Grant{}, 0, "", false
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return credential.Grant{}, 0, "", false
	}
	read := s.cachedIssueReader(registerPlanRoute)
	shown, found := read(w, r, issue)
	if !found {
		return credential.Grant{}, 0, "", false
	}
	if _, ok := s.treeChain(w, r, issue, shown, grant.Tree, read); !ok {
		return credential.Grant{}, 0, "", false
	}
	switch shown.Status {
	case "triage", "backlog", "icebox", "todo":
		return grant, 0, "", true
	}
	s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf(
		"%s is %s in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo",
		issue, shown.Status))
	return credential.Grant{}, 0, "", false
}

func (s *server) releaseWouldTake(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue string) bool {
	outside := func() bool {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", "issue is outside the architect tree")
		return false
	}
	if s.dispatch == nil {
		return outside()
	}
	held := &heldAnswer{header: w.Header()}
	read := s.cachedIssueReader(registerPlanRoute)
	shown, found := read(held, r, issue)
	if found {
		if _, found = s.treeChain(held, r, issue, shown, grant.Tree, read); found {
			if shown.Status == record.DoneStatus {
				s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf(
					"%s is done in Dispatch, and release_children releases no child Dispatch shows done, so no release would run a plan given for it now",
					issue))
				return false
			}
			return true
		}
	}
	if held.status == http.StatusNotFound || held.status == http.StatusForbidden {
		return outside()
	}
	w.WriteHeader(held.status)
	_, _ = w.Write(held.body.Bytes())
	return false
}

// TaskStopRequest is stop_task: the owner of a recorded issue stops one task of the plan Legion
// runs for it, so that a later version of the plan may change that task.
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
	s.applyFact(w, r, requestFactID("tasks/stop"), intake.TaskStopped{Issue: req.Issue, Task: req.Task, By: grant.Claim, Generation: recorded.Generation}, EmptyResponse{})
}

func (s *server) planAt(w http.ResponseWriter, r *http.Request, artifactID, reference string, version int, issue string) (plan.Plan, bool) {
	document, err := s.dispatch.PlanDocument(r.Context(), artifactID, version)
	switch {
	case errors.Is(err, dispatch.ErrNoBlocks):
		s.writeFailure(w, r, http.StatusBadGateway, "PLAN_UNREADABLE", fmt.Sprintf(
			"Dispatch gave version %d of %s without its blocks, so Legion cannot read a plan from it: that Dispatch predates the plan's blocks. Nothing was recorded; give the plan again once Dispatch is upgraded",
			version, artifactID))
		return plan.Plan{}, false
	case dispatch.Missing(err), err == nil && document.IssueKey != issue:
		s.writeFailure(w, r, http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE", fmt.Sprintf("%s is not a document of %s", artifactID, issue))
		return plan.Plan{}, false
	case errors.Is(err, dispatch.ErrStoredFile):
		s.writeFailure(w, r, http.StatusConflict, "PLAN_VERSION_STORED_FILE", fmt.Sprintf(
			"Dispatch serves version %d of %s as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. Nothing was recorded; give register_plan a version of the plan written as Markdown",
			version, artifactID))
		return plan.Plan{}, false
	case err != nil:
		s.refuseDispatchRead(w, r, fmt.Sprintf("%s at version %d", artifactID, version), registerPlanRoute)
		return plan.Plan{}, false
	}
	blocks := make([]plan.Block, len(document.Blocks))
	for i, block := range document.Blocks {
		blocks[i] = plan.Block(block)
	}
	given, err := plan.FromBlocks(artifactID, reference, version, blocks)
	if err != nil {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: err.Error() + "."}}))
		return plan.Plan{}, false
	}
	return given, true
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
