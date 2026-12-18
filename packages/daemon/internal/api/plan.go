package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
// the task it names (planAt, through plan.FromBlocks), and refuses with one reason for each cause
// of a plan this release does not carry out or no release can (plan.Refusals), the first
// plan.MostReasons of each kind named and the rest of it counted; each of those answers records
// nothing. A plan both take is recorded as intake.PlanGiven, its needs as task ids, whose rules of
// a later version are the workflow's, and answered with each task's needs, the tasks the version
// added (RegisteredPlan.Added) and the act each running task stands at (RunningStep), the last two
// of which the route reads from the store once the fact is taken (takenAt).
//
// The fact also carries the plan in force as the route reads it before the fact (heldAt): a later
// version is compared with it under the fact lock, where no read of Dispatch runs, and the part,
// the parent and the owner of each of its tasks are its document's alone, which no row stores, as
// is the text of each task whose grammar its row does not know (heldTaskTexts). The route reads
// them only for the plan the workflow will compare with.
//
// The fact's id is the issue, the generation the plan is given at, the document and the version.
// No id decides whether a registration is one already taken (intake.ApplyFact applies every
// PlanGiven): the workflow decides it against the store, and answers a give of the version that
// runs, or that the issue's first step will run, as taken, with the plan given, as its first
// registration was answered. Only an architect of the issue's tree gives a plan (planOwner, and
// the workflow's judgement of the owner under the fact lock). The answer to a give taken again is
// read as the first one is, so both read what the version added and where the tasks stand by one
// path. A failed read of the plan in force before the fact answers 500 RECORD_UNAVAILABLE and
// takes nothing. A held document version answers through planDocument: 502 PLAN_UNREADABLE for
// missing blocks, 404 ARTIFACT_NOT_ON_ISSUE for a missing version or another issue's document,
// 409 PLAN_VERSION_STORED_FILE for stored bytes, or refuseDispatchRead for another failed read;
// none takes the version. A failed read after the fact answers 500 RECORD_UNAVAILABLE with the
// version taken; giving the same registration again reads what it added and where its tasks stand
// again.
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
	grant, generation, ok := s.planOwner(w, r, req.GrantID, req.Issue)
	if !ok {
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
	// FromBlocks read each need as the task it names, so a need that names no task is Validate's,
	// and the plan recorded and answered holds task ids, which every reader of a need reads. Both
	// checks run, so a plan with two causes gets two reasons: what this release does not carry out
	// yet, then what no release can, each check naming at most plan.MostReasons causes of each kind.
	// Each judges the plan against the deployment the server is given (Options.Deployment), so a
	// role the deployment defines is a role a step names.
	refusals := plan.Refusals(given, s.deployment)
	if len(refusals) > 0 {
		s.writeRefusal(w, r, intake.PlanRefused(refusals))
		return
	}
	held, texts, ok := s.heldAt(w, r, req.Issue, generation, given, reference)
	if !ok {
		return
	}
	if !s.factTaken(w, r, fmt.Sprintf("plan:%s:%d:%s:%d", req.Issue, generation, artifactID, req.Version),
		intake.PlanGiven{Issue: req.Issue, Generation: generation, Plan: given, GivenBy: grant.Claim, Held: held, HeldTexts: texts}) {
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

// heldAt is the plan in force of issue at generation as register_plan reads it before the fact
// (intake.HeldPlan), given being the version the owner gives and reference its document as
// planAt read it, with the text of each of its tasks whose grammar the record does not know
// (heldTaskTexts). It reads the plan the workflow will compare given with (planComparison), and
// where given is a later version of its document, reads the version in force through the path
// the version given was read by (planDocument and planOf: dispatch.Client.PlanDocument,
// plan.FromBlocks), for the part, the parent and the owner of each of its tasks. No other give
// needs them: the workflow answers a give of the version in force taken, refuses a version of
// another document or one not later, and passes over a plan only earlier owners gave, before it
// compares any task; and version 0 of the default steps names no document, whose tasks have no
// part, parent or owner. The workflow refuses a give whose plan in force changed after this read
// (intake.HeldPlanChanged), so a give races no other. A read of the record that fails is answered
// 500 RECORD_UNAVAILABLE and a read of Dispatch as planAt answers it, each recording nothing,
// except the read of a plan the workflow passes over (passedOverHeld), which answers nothing.
func (s *server) heldAt(w http.ResponseWriter, r *http.Request, issue string, generation uint64, given plan.Plan, reference string) (intake.HeldPlan, []intake.HeldTaskText, bool) {
	comparison, stored, err := s.planComparison(r.Context(), issue, generation, given)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"Legion could not read the plan in force of %s, which a later version is compared with; nothing was recorded. Give register_plan the same version again", issue))
		return intake.HeldPlan{}, nil, false
	}
	if passed := comparison.PassedOver; passed != nil {
		// The workflow passes this plan over too and compares no task, unless the tree changes
		// before the fact so that it no longer does. Only where given is a later version of its
		// document does such a workflow compare tasks, so only there is the version read; any
		// other relation is taken or refused without its tasks, and the fact names the version
		// this read saw.
		if passed.ArtifactID == given.ArtifactID && passed.Version < given.Version {
			held, texts := s.passedOverHeld(r.Context(), issue, reference, stored)
			return held, texts, true
		}
		return intake.HeldPlan{ArtifactID: passed.ArtifactID, Version: passed.Version}, nil, true
	}
	if stored == nil || stored.Version.ArtifactID == "" {
		return intake.HeldPlan{}, nil, true
	}
	inForce := stored.Version
	if comparison.Relation != record.PlanIsLaterVersion {
		return intake.HeldPlan{ArtifactID: inForce.ArtifactID, Version: inForce.Version}, nil, true
	}
	document, ok := s.planDocument(w, r, inForce.ArtifactID, inForce.Version, issue)
	if !ok {
		return intake.HeldPlan{}, nil, false
	}
	read, ok := s.planOf(w, r, document, inForce.ArtifactID, reference, inForce.Version)
	if !ok {
		return intake.HeldPlan{}, nil, false
	}
	texts, ok := s.heldTaskTexts(w, r, issue, stored, document)
	if !ok {
		return intake.HeldPlan{}, nil, false
	}
	return intake.HeldPlanOf(read), texts, true
}

// planComparison is the plan the workflow will compare given with, of issue at generation, and how
// given stands to it (record.PlanComparisonOf), read in one short read-only transaction from one
// snapshot (repeatable read), since the plan's version, its tasks and steps and the issue's record
// are separate reads; the zero comparison where the generation holds no plan. stored is the plan
// in force read, which the comparison leaves out where the workflow passes it over.
func (s *server) planComparison(ctx context.Context, issue string, generation uint64, given plan.Plan) (record.PlanComparison, *record.StoredPlan, error) {
	if s.pool == nil || s.records == nil {
		return record.PlanComparison{}, nil, errors.New("record dependencies are unavailable")
	}
	var comparison record.PlanComparison
	var stored *record.StoredPlan
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = s.records.Plan(ctx, tx, issue, generation)
		if err != nil || stored == nil {
			return err
		}
		recorded, err := s.records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		comparison, err = record.PlanComparisonOf(ctx, s.records, tx, recorded, stored, given)
		return err
	})
	return comparison, stored, err
}

// passedOverHeld is heldAt's read of stored, a plan the workflow passes over, where the plan given
// is a later version of its document: the one relation in which a workflow that no longer passes
// it over compares tasks, so the version is read as heldAt reads a plan in force, with each task's
// part, parent and owner and the text of each task whose grammar the record does not know. It
// answers nothing: where a read fails the fact holds no version, which a workflow that still
// passes the plan over never reads and one that does not refuses (intake.HeldPlanChanged), so an
// earlier owner's plan that this build cannot read never keeps a replacement out.
func (s *server) passedOverHeld(ctx context.Context, issue, reference string, stored *record.StoredPlan) (intake.HeldPlan, []intake.HeldTaskText) {
	version := func(number int) (dispatch.DocumentVersion, bool) {
		document, err := s.dispatch.PlanDocument(ctx, stored.Version.ArtifactID, number)
		return document, err == nil && document.IssueKey == issue
	}
	document, ok := version(stored.Version.Version)
	if !ok {
		return intake.HeldPlan{}, nil
	}
	read, err := planFromDocument(document, stored.Version.ArtifactID, reference, stored.Version.Version)
	if err != nil {
		return intake.HeldPlan{}, nil
	}
	texts, missing, ok := heldTextsOf(stored, document, version)
	if !ok || missing != nil {
		return intake.HeldPlan{}, nil
	}
	return intake.HeldPlanOf(read), texts
}

// takenAt reads running tasks and the tasks added by a plan version in one snapshot.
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

// heldTaskTexts reconstructs legacy task text before the comparison fact is recorded: each task of
// stored, the plan the workflow will compare with, whose row does not know its text's grammar
// (record.PlanTask.MathKnown), as the version of the document that wrote it renders it. held is
// the version in force as heldAt read it; any other version a task names is read once through
// planDocument, outside the workflow transaction. Each text keeps its grammar beside it. The fact
// binds the reconstruction to the stored text and version; if another writer changes either
// before apply, the workflow compares nothing and the registration can be retried.
func (s *server) heldTaskTexts(w http.ResponseWriter, r *http.Request, issue string, stored *record.StoredPlan, held dispatch.DocumentVersion) ([]intake.HeldTaskText, bool) {
	texts, missing, ok := heldTextsOf(stored, held, func(version int) (dispatch.DocumentVersion, bool) {
		return s.planDocument(w, r, stored.Version.ArtifactID, version, issue)
	})
	if ok && missing != nil {
		s.refuseDispatchRead(w, r, fmt.Sprintf("task %s of %s at version %d", missing.Task, stored.Version.ArtifactID, missing.PlanVersion), registerPlanRoute)
		return nil, false
	}
	return texts, ok
}

// heldTextsOf is the text, with its grammar, of each task of stored whose row does not know its
// text's grammar, from that task's block in the version of the document it names: held for
// stored's own version, any other read once through version. ok is false where version fails;
// missing is the first task whose block its version does not hold.
func heldTextsOf(stored *record.StoredPlan, held dispatch.DocumentVersion, version func(int) (dispatch.DocumentVersion, bool)) (texts []intake.HeldTaskText, missing *record.PlanTask, ok bool) {
	versions := map[int]dispatch.DocumentVersion{stored.Version.Version: held}
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		if task.MathKnown() {
			continue
		}
		document, read := versions[task.PlanVersion]
		if !read {
			if document, read = version(task.PlanVersion); !read {
				return nil, nil, false
			}
			versions[task.PlanVersion] = document
		}
		at := slices.IndexFunc(document.Blocks, func(block dispatch.DocumentBlock) bool {
			return block.ID == task.Task && block.Type == plan.TaskBlockType
		})
		if at < 0 {
			return nil, task, true
		}
		block := document.Blocks[at]
		texts = append(texts, intake.HeldTaskText{Task: task.Task, Version: task.PlanVersion, StoredText: task.BlockText,
			Text: block.Text, Math: block.Math})
	}
	return texts, nil, true
}

// planOwner authorizes register_plan for an architect of the issue's tree, and answers the
// generation the plan is given at. A recorded issue is its tree's architects', the root's or a
// sub-architect's (architectOfRecord, by record.ArchitectOfTree, the rule every architect
// operation holds it to), and its plan is given at its generation. One the daemon has not
// recorded — a child before release_children records it — is the tree's when Dispatch's parent
// chain reaches the tree (treeChain) and it has not entered the workflow, triage, backlog, icebox
// or todo, and its plan is given at generation 0, where it waits for the issue's first step. These
// reads come before the fact lock, so each refusal here is an early one: the workflow judges the
// giver and the generation again on the record its fact reads (workflow's planGiven).
func (s *server) planOwner(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, uint64, bool) {
	grant, recorded, ok := s.architectOfRecord(w, r, grantID, issue)
	if !ok {
		return credential.Grant{}, 0, false
	}
	if recorded != nil {
		return grant, recorded.Generation, true
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return credential.Grant{}, 0, false
	}
	read := s.cachedIssueReader(registerPlanRoute)
	unrecorded, found := read(w, r, issue)
	if !found {
		return credential.Grant{}, 0, false
	}
	if _, ok := s.treeChain(w, r, issue, unrecorded, grant.Tree, read); !ok {
		return credential.Grant{}, 0, false
	}
	switch unrecorded.Status {
	case "triage", "backlog", "icebox", "todo":
		return grant, 0, true
	}
	s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf(
		"%s is %s in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo",
		issue, unrecorded.Status))
	return credential.Grant{}, 0, false
}

// TaskStopRequest is stop_task: the owner of a recorded issue stops one task of the plan Legion
// runs for it, so that a later version of the plan may change that task.
type TaskStopRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
}

// stopTask is stop_task: an architect of the tree of an issue the daemon has recorded
// (architectForIssue) stops one task of it, answered 200 with no body. The stop is the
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
	s.applyFact(w, r, requestFactID("tasks/stop"), intake.TaskStopped{Issue: req.Issue, Task: req.Task, By: grant.Claim, Generation: recorded.Generation}, EmptyResponse{})
}

// planAt reads the plan in version of document artifactID through planDocument and parses it
// (planOf). Every refusal records nothing.
func (s *server) planAt(w http.ResponseWriter, r *http.Request, artifactID, reference string, version int, issue string) (plan.Plan, bool) {
	document, ok := s.planDocument(w, r, artifactID, version, issue)
	if !ok {
		return plan.Plan{}, false
	}
	return s.planOf(w, r, document, artifactID, reference, version)
}

// planOf parses document, version of document artifactID as planDocument read it, as a plan
// (plan.FromBlocks) against reference, the document as a reference to one of its blocks names it
// (dispatch.DocumentRef). A parent and each needs word therefore name elements of this document
// alone. A block the plan's grammar cannot read is a refused plan with a reason naming the block,
// which records nothing.
func (s *server) planOf(w http.ResponseWriter, r *http.Request, document dispatch.DocumentVersion, artifactID, reference string, version int) (plan.Plan, bool) {
	given, err := planFromDocument(document, artifactID, reference, version)
	if err != nil {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: err.Error() + "."}}))
		return plan.Plan{}, false
	}
	return given, true
}

// planFromDocument is document's blocks read as a plan (plan.FromBlocks), as planOf reads them.
func planFromDocument(document dispatch.DocumentVersion, artifactID, reference string, version int) (plan.Plan, error) {
	blocks := make([]plan.Block, len(document.Blocks))
	for i, block := range document.Blocks {
		blocks[i] = plan.Block(block)
	}
	return plan.FromBlocks(artifactID, reference, version, blocks)
}

// planDocument reads one exact document version and classifies a failed read before any fact is
// recorded. The proposed plan, the plan in force and reconstructed held tasks use these refusals.
// A stored file needs a version written as Markdown, not another attempt to read the same stored
// bytes.
func (s *server) planDocument(w http.ResponseWriter, r *http.Request, artifactID string, version int, issue string) (dispatch.DocumentVersion, bool) {
	document, err := s.dispatch.PlanDocument(r.Context(), artifactID, version)
	switch {
	case errors.Is(err, dispatch.ErrNoBlocks):
		s.writeFailure(w, r, http.StatusBadGateway, "PLAN_UNREADABLE", fmt.Sprintf(
			"Dispatch gave version %d of %s without its blocks, so Legion cannot read a plan from it: that Dispatch predates the plan's blocks. Nothing was recorded; give the plan again once Dispatch is upgraded",
			version, artifactID))
		return dispatch.DocumentVersion{}, false
	case dispatch.Missing(err), err == nil && document.IssueKey != issue:
		s.writeFailure(w, r, http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE", fmt.Sprintf("%s at version %d is not a document of %s", artifactID, version, issue))
		return dispatch.DocumentVersion{}, false
	case errors.Is(err, dispatch.ErrStoredFile):
		s.writeFailure(w, r, http.StatusConflict, "PLAN_VERSION_STORED_FILE", fmt.Sprintf(
			"Dispatch serves version %d of %s as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. Nothing was recorded; give register_plan a version of the plan written as Markdown",
			version, artifactID))
		return dispatch.DocumentVersion{}, false
	case err != nil:
		s.refuseDispatchRead(w, r, fmt.Sprintf("%s at version %d", artifactID, version), registerPlanRoute)
		return dispatch.DocumentVersion{}, false
	}
	return document, true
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
