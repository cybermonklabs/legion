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
	Plan   RegisteredPlan      `json:"plan,omitzero"`
	Staged *StagedPlanResponse `json:"staged,omitempty"`
}

type StagedPlanResponse struct {
	Operation string `json:"operation"`
	State     string `json:"state"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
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
// none (shaping.go's AnswerPlanRegister case).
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
// caller below it is served none. Running is the act the task
// stands at once the version is taken (RunningStep), a list of one entry, and is left out for a
// task that does not run: one that waits, is stopped or is done. It arrived at
// runningStepContract.
type RegisteredTask struct {
	ID             string        `json:"id"`
	Steps          []string      `json:"steps"`
	Needs          *[]string     `json:"needs,omitempty"`
	Attests        *[]string     `json:"attests,omitempty"`
	Running        []RunningStep `json:"running,omitempty"`
	UnverifiedRefs []string      `json:"unverifiedRefs,omitempty"`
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

// registerPlanRoute is register_plan as a refusal names it, the operation the caller retries.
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

// writeRefusal writes a committed refusal: a refused plan with its reasons beside the code
// (PlanRefusal), and every other refusal as its code and its sentence (writeFailure). Both are
// the refusal answer, written through the one writer every answer goes through.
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

// registerPlan is register_plan. It authorizes the owner (planOwner), reads the
// document's approval for the version Dispatch has and the issue carrying it (documentOfIssue),
// reads the plan's blocks at the version given, each task block in its place and each need as
// the task it names (planAt, through plan.FromBlocks), judges it with each step role no role of it
// defines as a role whose type and model are unknown before it reads any role file
// (plan.Deployment.Unread), adds to the
// roles the plan defines each role its issue's repository defines for a step that names no other
// role (withRepositoryRoles), and refuses with one reason for each cause of a plan this release
// does not carry out or no release can, each role file that defines no role among them
// (plan.RegistrationRefusals), the first plan.MostReasons of each kind named and the rest of it
// counted; each of those answers records nothing. A plan both take is recorded as
// intake.PlanGiven, its needs as task ids, whose rules of a later version are the workflow's, and
// answered with each task's needs, the tasks the version added (RegisteredPlan.Added) and the act
// each running task stands at (RunningStep), the last two of which the route reads from the store
// once the fact is taken (takenAt).
//
// The fact also carries the plan in force as the route reads it before the fact (heldAt): a later
// version is compared with it under the fact lock, where no read of Dispatch runs, and the part,
// the parent and the owner of each of its tasks are its document's alone, which no row stores.
//
// The fact's id is the issue, the generation the plan is given at, the document and the version.
// No id decides whether a registration is one already taken (intake.ApplyFact applies every
// PlanGiven): the workflow decides it against the store, and answers a give of the version that
// runs, or that the issue's first step will run, as taken, with the plan given, as its first
// registration was answered. Only an architect of the issue's tree gives a plan (planOwner, and
// the workflow's judgement of the owner under the fact lock). The answer to a give taken again is
// read as the first one is, so both read what the version added and where the tasks stand by one
// path. A read that fails is answered 500 RECORD_UNAVAILABLE, with the version taken, and the same
// registration given again reads it again.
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
	grant, generation, adopting, giver, ok := s.planOwner(w, r, req.GrantID, req.Issue)
	if !ok {
		return
	}
	operation := intake.StagedPlanOperation(req.Issue, artifactID, req.Version)
	if s.answerPlanReservation(w, r, req.Issue, operation) {
		return
	}
	approval, ok := s.documentOfIssue(w, r, artifactID, req.Issue, registerPlanRoute)
	if !ok {
		return
	}
	// The version is the caller's; only Dispatch's read says the document has it.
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
	partsOnly, stages, ok := s.planRegistrationContext(w, r, req.Issue, generation, given)
	if !ok {
		return
	}
	if stages && !s.supportsPlanStaging(w, r) {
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
	// A refusal independent of the repository should not be masked by a failed file read.
	// Until the files are read, their roles' types and models are unknown.
	unreadJudged := s.deployment
	unreadJudged.Unread = unread
	if refusals := registrationRefusals(given, unreadJudged, partsOnly); len(refusals) > 0 {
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
		if refusals := registrationRefusals(given, readJudged, partsOnly, roleFiles...); len(refusals) > 0 {
			s.writeRefusal(w, r, intake.PlanRefused(refusals))
			return
		}
	}
	reused, err := s.readReaddedRefs(r.Context(), req.Issue, generation, given, held)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			"Legion could not read the task removal record; nothing was recorded. Retry register_plan.")
		return
	}
	fact := intake.PlanGiven{Issue: req.Issue, Generation: generation, Plan: given, GivenBy: grant.Claim, Giver: giver, Held: held, Adopting: adopting,
		Readded: reused, StagingSupported: s.planStagingSupported(r)}
	if !s.factTaken(w, r, fmt.Sprintf("plan:%s:%d:%s:%d", req.Issue, generation, artifactID, req.Version), fact) {
		return
	}
	if stages && s.answerPlanReservation(w, r, req.Issue, operation) {
		return
	}
	running, added, unverified, err := s.takenAt(r.Context(), req.Issue, generation, artifactID, req.Version)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"Legion took version %d of the plan, but could not read what it added and where its tasks stand; give register_plan the same version again to read them", req.Version))
		return
	}
	taken := registeredPlan(given, running, added)
	for i := range taken.Tasks {
		taken.Tasks[i].UnverifiedRefs = unverified[taken.Tasks[i].ID]
	}
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: taken})
}

// withPinnedRoles is given with the role pinned holds of each name a step of given names, once,
// that neither Legion (plan.IsLegionName) nor given's blocks define, where pinned holds one: a role
// a role file gave the plan in force (heldAt), which a later version keeps, so a change of the file
// reaches no task a later version leaves alone. unread is each other such name, in the order the
// steps name them, whose role file withRepositoryRoles reads.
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

// withRepositoryRoles is given with each role its issue's repository defines for names, the step
// roles no role of given defines (withPinnedRoles), added to the roles the plan defines: the
// daemon's answer (Options.RepositoryRoles), one read of at most one file for each name, so the
// plan's distinct step roles bound the reads. The fact records such a role as one of the plan's,
// so every later reader of the plan in force — a launch's prompt, model and App, the harness, a
// pod's slots — takes it as a role the plan defines, judged as one by plan.RegistrationRefusals.
// roleFiles is the daemon's reason for each file that defines no role, in the order of names, and
// unresolved is each such name, which the plan's judgment takes as a role it has not read
// (plan.Deployment.Unread), so the refusal names the file and no role nobody defines. A read that
// fails is answered 502 REPOSITORY_READ_FAILED and records nothing.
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

// heldAt is the plan in force of issue at generation as register_plan reads it before the fact
// (intake.HeldPlan), given being the version the owner gives and reference its document as
// planAt read it. It reads the plan in force, the issue_plans row of that generation and its roles
// (planInForce), and where given is a later version of the same document, reads the version in
// force through the path the version given was read by (planAt: dispatch.Client.PlanDocument,
// plan.FromBlocks), for the part, the parent and the owner of each of its tasks. No other give
// needs them: the workflow answers a give of the version in force taken, and refuses a version of
// another document or one not later, before it compares any task; and version 0 of the default
// steps names no document, whose tasks have no part, parent or owner. The workflow refuses a give
// whose plan in force changed after this read (intake.HeldPlanChanged), so a give races no other.
// A read of the record that fails is answered 500 RECORD_UNAVAILABLE and a read of Dispatch as
// planAt answers it, each recording nothing.
//
// For the same document at the same or a later version, roles from files come from the stored
// plan, so editing a role file cannot change an already running task. The workflow alone decides
// whether the version in force still bars a give.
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

// filePinned is each role of recorded, the roles a plan in force records, whose name no role of
// blocks, the roles that version's own blocks define, bears: a role a role file gave the plan, by
// name.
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

// planInForce is the plan in force of issue at generation (record.Store.Plan), read in one short
// read-only transaction (store.ReadOnly); nil where the generation holds no plan.
func (s *server) planInForce(ctx context.Context, issue string, generation uint64) (*record.StoredPlan, error) {
	if s.pool == nil || s.records == nil {
		return nil, errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read the plan in force of "+issue,
		func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
			return s.records.Plan(ctx, tx, issue, generation)
		})
}

// takenAt reads running tasks, the tasks a version added and refs still waiting for verification in one snapshot.
func (s *server) takenAt(ctx context.Context, issue string, generation uint64, artifactID string, version int) ([]record.RunningStep, []string, map[string][]string, error) {
	if s.pool == nil || s.records == nil {
		return nil, nil, nil, errors.New("record dependencies are unavailable")
	}
	var running []record.RunningStep
	var added []string
	var unverified map[string][]string
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if added, err = s.records.PlanAdded(ctx, tx, issue, generation, artifactID, version); err != nil {
			return err
		}
		stored, err := s.records.Plan(ctx, tx, issue, generation)
		if err != nil || stored == nil {
			return err
		}
		if running, err = stored.Running(); err != nil {
			return err
		}
		unverified, err = record.UnverifiedReaddedTaskRefs(ctx, tx, issue, generation)
		return err
	})
	return running, added, unverified, err
}

// planOwner authorizes register_plan for an architect of the issue's tree, and answers the
// generation the plan is given at and, for an issue the record holds in another tree, the
// architect's tree its plan waits for (adopting, intake.PlanGiven.Adopting). A recorded issue is
// its tree's architects', the root's or a sub-architect's (ownedIssue, by record.ArchitectOfTree,
// the rule every architect operation holds it to), and its plan is given at its generation, but
// for a child parked at done whose next todo runs it again at a first step
// (record.ReentersAtFirstStep): what an adoption leaves of each record it moves beneath a released
// member, and a person's move to the backlog of a child. Its plan is given at generation 0, where
// it waits for that step, as the plan of a child not recorded yet does. One
// the daemon has not recorded — a child before release_children records it — is the tree's when
// Dispatch's parent chain reaches the tree (treeChain) and it has not entered the workflow,
// triage, backlog, icebox or todo, and its plan is given at generation 0, where it waits for the
// issue's first step. So is one the record holds in another tree whose Dispatch parent chain
// reaches the architect's tree: an issue that tree's release_children would adopt, a member of a
// parked tree a person moved under it among them. Its plan is given at generation 0 with adopting
// the architect's tree, and the first step of the run that release starts takes it; the workflow
// judges whether that release would adopt the issue and refuses ISSUE_OUTSIDE_TREE where it would
// not (workflow's requestRefusal). Before, such an issue was refused ISSUE_OUTSIDE_TREE until its
// release, whose first step could start at once on a plan of the tree it left. These reads come
// before the fact lock, so each refusal here is an early one: the workflow judges the giver and
// the generation again on the record its fact reads (workflow's planGiven).
func (s *server) planOwner(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, uint64, string, plan.Giver, bool) {
	grant, ok := s.redeem(w, r, grantID)
	if !ok {
		return credential.Grant{}, 0, "", "", false
	}
	if grant.Role == claim.RoleSubOwner && !grant.Controller {
		generation, giver, ok := s.subOwnerForPlan(w, r, grant, issue)
		return grant, generation, "", giver, ok
	}
	if !s.requireArchitectGrant(w, r, grant) {
		return credential.Grant{}, 0, "", "", false
	}
	recorded, owned, err := s.ownedIssue(r.Context(), issue, grant.Claim)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read issue tree membership")
		return credential.Grant{}, 0, "", "", false
	}
	if recorded != nil && owned {
		// A child parked at done runs again at a first step at its next todo, a new generation whose
		// first step takes the newest plan its owner gave: its plan waits at generation 0 for that
		// step, as an unrecorded child's does (record.ReentersAtFirstStep).
		// The read locks the merge read row it reads (record.Store.PendingMergeRead), so it runs in a
		// transaction of its own that may take that lock, and writes nothing.
		var reenters bool
		err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			reenters, err = record.ReentersAtFirstStep(ctx, s.records, tx, *recorded)
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, "api: read whether a child parked at done runs again at a first step", "issue", issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read whether %s runs again at a first step", issue))
			return credential.Grant{}, 0, "", "", false
		}
		if reenters {
			return grant, 0, "", "", true
		}
		return grant, recorded.Generation, "", "", true
	}
	if recorded != nil {
		if s.releaseWouldTake(w, r, grant, issue) {
			return grant, 0, grant.Tree, "", true
		}
		return credential.Grant{}, 0, "", "", false
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return credential.Grant{}, 0, "", "", false
	}
	read := s.cachedIssueReader(registerPlanRoute)
	shown, found := read(w, r, issue)
	if !found {
		return credential.Grant{}, 0, "", "", false
	}
	if _, ok := s.treeChain(w, r, issue, shown, grant.Tree, read); !ok {
		return credential.Grant{}, 0, "", "", false
	}
	switch shown.Status {
	case "triage", "backlog", "icebox", "todo":
		return grant, 0, "", "", true
	}
	s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf(
		"%s is %s in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo",
		issue, shown.Status))
	return credential.Grant{}, 0, "", "", false
}

// releaseWouldTake says whether grant's architect may give a plan for issue, which the record holds
// in a tree the architect is no architect of, before its release: Dispatch's parent chain of the
// issue reaches grant's tree (treeChain), which the workflow cannot read under the fact lock, and
// Dispatch does not show the issue done, which release_children never releases (releasableChild):
// that answer is 409 ISSUE_ALREADY_RELEASED, as for a released issue the daemon has not recorded.
// The workflow judges the rest, whether that tree's release would adopt the issue into a run that
// starts at a first step (requestRefusal). Where Dispatch does not have the issue, or its chain
// does not reach the tree, the answer stays the one register_plan gave every issue of another
// tree: 403 ISSUE_OUTSIDE_TREE, issue is outside the architect tree. Any other failure of the read
// is answered as the read answers it, such as Dispatch failing to answer. A daemon with no Dispatch
// gives the 403 too.
func (s *server) releaseWouldTake(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue string) bool {
	outside := func() bool {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", "issue is outside the architect tree")
		return false
	}
	if s.dispatch == nil {
		return outside()
	}
	// The read and the walk answer their own failures; they write to held, so that this route
	// chooses which answer goes out (heldAnswer, which keeps the route's own header).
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

const AnswerTaskStop AnswerID = "task-stop"

const taskStopNoPlanMessage = "Nothing was stopped. This issue has no task until its tree registers a plan."

type TaskStopResponse struct {
	Message string `json:"message,omitempty"`
}

// stopTask is stop_task: an architect of the tree of an issue the daemon has recorded
// (architectForIssue) stops one task of it. An issue that has been taken in but has no plan
// waits for its owner to select one instead of settling a default task. The stop is the
// workflow's (intake.TaskStopped), at the generation the route read: the workflow judges the
// owner and the generation again under the fact lock, since an adoption or a new run can commit
// between this read and the fact, and it answers a task the plan does not hold (TaskNotFound), one
// that is done (TaskDone), and every task of an issue whose experiment's group runs the project's
// default steps (intake.TaskNotStopped, PLAN_NOT_TAKEN). This route's own refusals are the early ones.
// Each request is its own fact (requestFactID): a task the owner stops, starts again with a later
// version and stops once more is stopped twice, and a retry of a stop already applied finds the
// task stopped, which changes nothing.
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
	result, ok := s.takeFact(w, r, requestFactID("tasks/stop"),
		intake.TaskStopped{Issue: req.Issue, Task: req.Task, By: grant.Claim, Generation: recorded.Generation})
	if !ok {
		return
	}
	var answer TaskStopResponse
	if result.TaskStopUnselected {
		answer.Message = taskStopNoPlanMessage
	}
	s.writeAnswer(w, r, AnswerTaskStop, http.StatusOK, answer)
}

// planAt is the plan in version of the document artifactID, which documentOfIssue already held
// to issue: its blocks as Dispatch gives them for that version (dispatch.Client.PlanDocument),
// read as a plan (plan.FromBlocks) against reference, the document as a reference to one of its
// blocks names it (dispatch.DocumentRef). So a `parent` puts a block under a block of this
// document alone, and a `needs` word names an element of this document alone. A block the plan's
// grammar cannot read, a `parent` that is not one reference among them, is a refused plan whose
// one reason names the block; a Dispatch that gives no blocks cannot show Legion a plan at all. A
// version Dispatch serves as a stored file's bytes (dispatch.ErrStoredFile) is 409
// PLAN_VERSION_STORED_FILE naming that version: a read of it again answers the same bytes, so the
// refusal asks for a version written as Markdown, where a failed read asks for the same call again.
// Every refusal records nothing.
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

// registeredPlan is given as register_plan answers it: the tasks the version added (added, as the
// store recorded them, [] for nil), each task with the tasks it needs, and each task that runs with
// the act it stands at (record.StoredPlan.Running).
func registeredPlan(given plan.Plan, running []record.RunningStep, added []string) RegisteredPlan {
	tasks := make([]RegisteredTask, len(given.Tasks))
	for i, task := range given.Tasks {
		needs := task.Needs
		if needs == nil {
			needs = []string{}
		}
		tasks[i] = RegisteredTask{ID: task.ID, Steps: plan.Words(task.Steps), Needs: &needs}
		if attests := task.Attests; attests != nil {
			tasks[i].Attests = &attests
		}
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
