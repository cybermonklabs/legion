package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/childstep"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// EmptyResponse is every accepted mutating route whose caller needs no result beyond success.
type EmptyResponse struct{}

// GateRegisterRequest records the document version an architect asked a human to approve, for one
// step of the tree's design gate. Step is the step the document is for, which a deployment that
// gates one step alone may leave out; the deployment's list says which steps it takes, with
// criteria beside a list that names spec and not criteria (registeredStep), and each step binds
// to a document of its own (gateRegister).
//
// BasisArtifactID, BasisVersion and Reason name a basis: the same step's document of an ancestor on
// the issue's Dispatch child_of chain, at its latest version, where Dispatch reports a person's
// approval standing for that version, whatever version the person approved (R5 of
// dispatch://INFRA-6065), or where an open approval request asks a person to approve it, and the
// architect's reason, which the daemon posts on the issue (dispatch://INFRA-3320, R1). The three
// come together or not at all (refuseBasisInput), and the daemon checks the basis against what
// Dispatch shows before it records it (registrationBasis).
type GateRegisterRequest struct {
	GrantID         string            `json:"grantId"`
	Issue           string            `json:"issue"`
	ArtifactID      string            `json:"artifactId"`
	Version         int               `json:"version"`
	Step            record.DesignStep `json:"step,omitempty"`
	BasisArtifactID string            `json:"basisArtifactId,omitempty"`
	BasisVersion    int               `json:"basisVersion,omitempty"`
	Reason          string            `json:"reason,omitempty"`
}

// GateRegisterResponse confirms the gate registration fact committed.
type GateRegisterResponse struct{}

// ChildTodoResponse answers set_child_todo: the child, its Dispatch status once the request is
// done, whether it runs a phase now, and, when it does not, why it cannot start. Why is the record
// route's own answer for the child (Issue.Why), so read_record says the same.
type ChildTodoResponse struct {
	Issue   string   `json:"issue"`
	Status  string   `json:"status"`
	Running bool     `json:"running"`
	Why     *WhyView `json:"why,omitempty"`
}

// PhaseBackwardRequest asks a phase worker to return its own issue to an earlier phase, or an
// architect to return an issue it owns from accepting. An architect may own more issues than its
// own, so it names the issue; a phase worker's grant names its own, so issue may be left out and,
// when given, must be the grant's. ReturnTo names the step of the task the move returns to by its
// place, 1 for its first: the workflow judges it as it judges a failed step's, and to must be the
// phase that step runs as. Task names the task of the issue's plan the architect's move is of
// (intake.BackwardMove.Task), optional: one that names none is of the one task at accepting. A
// phase worker's move is of the task of the step its claim's agent runs, so its task may be left
// out and, when given, must be that one (TASK_NOT_GRANTS). An issue with no plan rows holds no
// task, and either move that names one there is refused (TASK_NOT_AT_PHASE).
type PhaseBackwardRequest struct {
	GrantID  string      `json:"grantId"`
	To       phase.Phase `json:"to"`
	Reason   string      `json:"reason"`
	Issue    string      `json:"issue,omitempty"`
	ReturnTo *int        `json:"returnTo,omitempty"`
	Task     string      `json:"task,omitempty"`
}

// PhaseBackwardResponse confirms the phase-backward fact committed.
type PhaseBackwardResponse struct{}

// PhaseRetryRequest records the retry-or-escalate choice of the architect that owns a held issue.
// Reason is why the architect made it, and both decisions carry it: a retry writes it into the
// task the restarted role is given and into the daemon's own log line for the release, and an
// escalation sends it to the controller in the held notice, beside the cause that hold already
// names (record.Notice.Escalation). A request naming none leaves the daemon's own words in the
// restarted role's task and the escalation's notice without the field, so it is optional. Task
// is the held task of the issue's plan the decision is of (intake.RetryOrEscalate.Task), optional
// too: a request that names none is of the one held task, and the workflow refuses it where two
// or more are held (TASK_REQUIRED), and a named task that is not held (TASK_NOT_AT_PHASE).
type PhaseRetryRequest struct {
	GrantID  string                         `json:"grantId"`
	Issue    string                         `json:"issue"`
	Decision intake.RetryOrEscalateDecision `json:"decision"`
	Reason   string                         `json:"reason,omitempty"`
	Task     string                         `json:"task,omitempty"`
}

// PhaseRetryResponse confirms the retry-or-escalate fact committed.
type PhaseRetryResponse struct{}

// SignOffRequest records the owning architect's acceptance of an issue in accepting. Task names
// the task of the issue's plan it accepts (intake.SignOff.Task), optional: one that names none is
// of the one task at accepting.
type SignOffRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task,omitempty"`
}

// SignOffResponse confirms the sign-off fact committed.
type SignOffResponse struct{}

// RootCloseRequest is a root architect's close of its tree before the tree's first phase starts,
// with the reason posted on the issue.
type RootCloseRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Reason  string `json:"reason"`
}

// ChildRequest names the child of the architect's tree that set_child_todo sets todo or
// rerun_child runs again.
type ChildRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
}

// architectGrant is the grant of an owner, the role claim.OwnsPlan names, which the plan routes
// take (planOwner) and which every operation of a tree's architect takes too (architectForIssue):
// today those are one set of grants, since each owner is an architect and each architect owns the
// plans of its tree's issues. A release that makes an owner of another role splits them here: the
// plan routes keep this check, and a tree architect's operations take a check of the architect
// role, which claim.OwnsPlan then no longer names.
func (s *server) architectGrant(w http.ResponseWriter, r *http.Request, id string) (credential.Grant, bool) {
	grant, ok := s.redeem(w, r, id)
	if !ok {
		return credential.Grant{}, false
	}
	if grant.Controller || !claim.OwnsPlan(grant.Role) {
		s.writeFailure(w, r, http.StatusForbidden, "ARCHITECT_REQUIRED", "architect grant required")
		return credential.Grant{}, false
	}
	return grant, true
}

func (s *server) phaseWorkerGrant(w http.ResponseWriter, r *http.Request, id string) (credential.Grant, bool) {
	grant, ok := s.redeem(w, r, id)
	if !ok {
		return credential.Grant{}, false
	}
	if grant.Controller || !isPhaseWorker(grant.Role) {
		s.writeFailure(w, r, http.StatusForbidden, "PHASE_WORKER_REQUIRED", "phase worker grant required")
		return credential.Grant{}, false
	}
	return grant, true
}

// isPhaseWorker says whether role works a phase of an issue: every role but the architect, Legion's
// five workers and each role the deployment defines, which works the issue's step. It reads the
// role, never the settings.
func isPhaseWorker(role claim.Role) bool {
	return claim.IsRole(role) && role != claim.RoleArchitect
}

// recordedIssue reads the issue record, whose tree root is the single source of tree membership
// after Task 3.15. The read authorizes the caller; the fact itself still enters workflow through
// ApplyFact's one write transaction.
func (s *server) recordedIssue(ctx context.Context, issue string) (*record.Issue, error) {
	if s.pool == nil {
		return nil, errors.New("record dependencies are unavailable")
	}
	var recorded *record.Issue
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = s.records.Issue(ctx, tx, issue)
		return err
	})
	return recorded, err
}

// ownedIssue reads the issue record and whether architect owns it, an architect of its tree now
// (record.ArchitectOfTree), in one read-only transaction: the one rule of who owns an issue, which
// the workflow holds the giver of a stored plan to at the issue's first step. owned is false where
// the daemon has not recorded the issue.
func (s *server) ownedIssue(ctx context.Context, issue string, architect claim.Token) (recorded *record.Issue, owned bool, err error) {
	recorded, _, owned, err = s.readOwnedIssue(ctx, issue, architect, false)
	return recorded, owned, err
}

// ownedIssueInTree is ownedIssue that also answers members, every record of the issue's tree, read
// in the same transaction and judged over (record.ArchitectOfTreeIn): what childOfTree judges the
// rest of its request over, so that request reads the tree once.
func (s *server) ownedIssueInTree(ctx context.Context, issue string, architect claim.Token) (recorded *record.Issue, members []record.Issue, owned bool, err error) {
	return s.readOwnedIssue(ctx, issue, architect, true)
}

// readOwnedIssue is ownedIssue, and with tree ownedIssueInTree.
func (s *server) readOwnedIssue(ctx context.Context, issue string, architect claim.Token, tree bool) (recorded *record.Issue, members []record.Issue, owned bool, err error) {
	if s.pool == nil || s.records == nil {
		return nil, nil, false, errors.New("record dependencies are unavailable")
	}
	err = store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if recorded, err = s.records.Issue(ctx, tx, issue); err != nil || recorded == nil {
			return err
		}
		if tree {
			if members, err = s.records.TreeIssues(ctx, tx, recorded.Tree); err != nil {
				return err
			}
			owned, err = record.ArchitectOfTreeIn(architect, *recorded, members)
		} else {
			owned, err = record.ArchitectOfTree(ctx, s.records, tx, architect, *recorded)
		}
		return err
	})
	if err != nil || recorded == nil {
		return nil, nil, false, err
	}
	return recorded, members, owned, nil
}

// childAndTree is key's record, in whatever tree it is and nil where the daemon holds none, and
// every record of tree, read in one read-only transaction: the state set_child_todo decides on.
func (s *server) childAndTree(ctx context.Context, key, tree string) (*record.Issue, []record.Issue, error) {
	if s.pool == nil || s.records == nil {
		return nil, nil, errors.New("record dependencies are unavailable")
	}
	var recorded *record.Issue
	var members []record.Issue
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if recorded, err = s.records.Issue(ctx, tx, key); err != nil {
			return err
		}
		members, err = s.records.TreeIssues(ctx, tx, tree)
		return err
	})
	return recorded, members, err
}

// architectForIssue authorizes an architect's operation on a recorded issue it owns, an architect
// of the issue's tree now (architectOfRecord), and returns the grant and that record.
func (s *server) architectForIssue(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, record.Issue, bool) {
	grant, recorded, ok := s.architectOfRecord(w, r, grantID, issue)
	if !ok || s.notRecorded(w, r, recorded) {
		return credential.Grant{}, record.Issue{}, false
	}
	return grant, *recorded, true
}

// architectOfRecord authorizes an architect's grant for issue, and answers the daemon's record of
// issue, nil where it holds none, which each caller answers in its own way. A recorded issue is
// the grant's only where its architect is an architect of the issue's tree now (ownedIssue,
// record.ArchitectOfTree), the rule every architect operation holds it to; any other is refused
// 403 ISSUE_OUTSIDE_TREE (notOwned).
func (s *server) architectOfRecord(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, *record.Issue, bool) {
	grant, ok := s.architectGrant(w, r, grantID)
	if !ok {
		return credential.Grant{}, nil, false
	}
	recorded, owned, err := s.ownedIssue(r.Context(), issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) {
		return credential.Grant{}, nil, false
	}
	return grant, recorded, true
}

// notOwned answers the refusal of an architect's request on an issue whose read of ownership
// (ownedIssue, ownedIssueInTree) failed, or found the issue recorded and owned by an architect of
// another tree, and says whether it refused.
func (s *server) notOwned(w http.ResponseWriter, r *http.Request, recorded *record.Issue, owned bool, err error) bool {
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read issue tree membership")
		return true
	}
	if recorded != nil && !owned {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", "issue is outside the architect tree")
		return true
	}
	return false
}

// notRecorded refuses an architect's request on an issue the daemon holds no record of, and says
// whether it refused.
func (s *server) notRecorded(w http.ResponseWriter, r *http.Request, recorded *record.Issue) bool {
	if recorded == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return true
	}
	return false
}

// requestFactID names one API request's fact. A grant serves every request its command makes, so
// the grant cannot name the request: each request is its own fact, applied by its one exchange.
func requestFactID(route string) string {
	return "api:" + route + ":" + rand.Text()
}

// applyFact applies one fact of a fact route and answers the empty object every fact route
// answers (AnswerEmptyObject), or the refusal the workflow committed.
func (s *server) applyFact(w http.ResponseWriter, r *http.Request, eventID string, fact intake.Fact, response any) {
	if s.factTaken(w, r, eventID, fact) {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, response)
	}
}

// factTaken applies one fact of a fact route and says whether the workflow took it, or writes the
// failure of the apply or the refusal the workflow committed and answers false. A route whose
// answer is not the empty object, register_plan's (AnswerPlanRegister), reads what it answers once
// the fact is taken and writes that itself.
func (s *server) factTaken(w http.ResponseWriter, r *http.Request, eventID string, fact intake.Fact) bool {
	if s.pool == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return false
	}
	result, err := s.apply(r.Context(), "api", eventID, fact)
	if err != nil {
		s.logRequestFailure(r, err, "api: apply the fact of a fact route", "event", eventID)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply fact")
		return false
	}
	if result.Refusal != nil {
		s.writeRefusal(w, r, result.Refusal)
		return false
	}
	return true
}

func (s *server) gateRegister(w http.ResponseWriter, r *http.Request) {
	var req GateRegisterRequest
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
	if s.refuseBasisInput(w, r, req) {
		return
	}
	artifactID := strings.ToLower(req.ArtifactID)
	grant, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
	// The gate is the tree root's: its opening lets each issue of the whole tree start its task's
	// first step, so a child's document cannot stand in for the root's review.
	if !ok || !s.rootArchitectOf(w, r, grant, recorded, gateRoute) {
		return
	}
	step, ok := s.registeredStep(w, r, req.Step)
	if !ok {
		return
	}
	// The issue is read before the approval, so every review that read does not show has a later
	// event sequence: a review the gate applies after this read places after it. The same read
	// names the issue's parent, which a basis and the view fact walk up from. The read's own time
	// is taken before the approval too, so the verdict it carries is marked no earlier than the
	// moment Dispatch gave it.
	root, ok := s.gateIssue(w, r, req.Issue)
	if !ok {
		return
	}
	since, readAt := root.LastSeq, time.Now().UTC()
	approval, ok := s.documentOfIssue(w, r, artifactID, req.Issue, "register_gate")
	if !ok {
		return
	}
	// Each step records its own document, so a registration of another of the issue's documents
	// would hold the step open for ever with a document no approval of it opens. A deployment
	// that gates no step asks nobody, so nothing turns on which document its one record names,
	// and it takes whatever the architect registers, as it always has under `gates.design: off`.
	if len(s.steps) > 0 && !stepDocument(step, approval) {
		s.writeFailure(w, r, http.StatusConflict, "GATE_STEP_DOCUMENT_MISMATCH", fmt.Sprintf(
			"%s is not the %s step's document of %s; that step records the issue's %s", artifactID, step, req.Issue, step.Document()))
		return
	}
	// The version registered is the caller's; only Dispatch's read says the document has it. A
	// version Dispatch does not show would record a gate no person's review can open.
	if req.Version > approval.LatestVersion {
		s.writeFailure(w, r, http.StatusConflict, "VERSION_NOT_IN_DISPATCH", fmt.Sprintf(
			"Dispatch shows %s at version %d, not %d; register the version you requested approval of", artifactID, approval.LatestVersion, req.Version))
		return
	}
	// What this read found of the person's review, and who gave it, travels with the registration,
	// so a spec a person approved or asked changes of before the architect registered is applied at
	// once: the gate opens, or closes with the architect told. The read's own start is its sequence
	// alone: no time this read shows is the read's own (the latest review's time is that review's),
	// and every act Dispatch records after the read carries a later sequence. The approval request
	// the read found open, and whose turn it waits on, travel with it too, for the registration to
	// mirror.
	//
	// What the read records is the one rule the gate seed applies too (intake.ReadApproval), so the
	// two record the same of one Dispatch body: with a Dispatch that sends digest_owed, the
	// approval Dispatch shows at the version the person approved, which can be below the latest,
	// with its reviewer, also while the digest is owed (R3 of dispatch://INFRA-6065), and, where
	// no digest is owed, the verdict at the latest version, marked by the read: the root's sequence
	// and the read's own time, each raised to the review's where Dispatch's runs ahead, so no review
	// the read shows is marked after the verdict it gave (registeredVerdict in the workflow).
	read := intake.ReadApproval(approval, since, readAt, false)
	fact := intake.GateRegistered{Issue: req.Issue, Step: step, ArtifactID: artifactID, Version: req.Version, ReviewedBy: read.Actor,
		DispatchVersion: approval.LatestVersion, Since: record.EventMark{Seq: since},
		RequestAsk: approval.AskID, RequestWaitsOnAgent: approval.AskID != "" && approval.WaitingOn == "agent",
		DigestOwed: read.DigestOwed, Verdict: read.Verdict, VerdictMark: read.VerdictMark, CurrentSHA256: read.CurrentSHA256,
		By: grant.Claim, Generation: recorded.Generation}
	switch read.Kind {
	case intake.DispatchArtifactApproved:
		fact.ApprovedVersion, fact.ApprovedMark = read.Version, read.Mark
	case intake.DispatchArtifactChangesRequested:
		fact.ChangesRequestedVersion, fact.ChangesReason, fact.ChangesRequestedMark = read.Version, read.Reason, read.Mark
	}
	// A basis is checked against everything Dispatch shows of it and of the root, and recorded with
	// the registration, or the call is refused and records nothing. Every registration of the spec
	// step records the view fact (R4): on a basis, the ancestor it rests on, which the basis check
	// read the root as a view on; otherwise whatever viewFact reads.
	if req.basisNamed() {
		if fact.Basis, ok = s.registrationBasis(w, r, grant, req, step, root, artifactID, approval); !ok {
			return
		}
	}
	switch {
	case step != record.DesignStepSpec:
	case fact.Basis != nil:
		fact.ViewOf = fact.Basis.Issue
	default:
		if fact.ViewOf, ok = s.viewFact(w, r, root); !ok {
			return
		}
	}
	// A re-admitted root's architect registers its spec again, often at the same version: each
	// generation's registration is its own fact. The fact's id names the read as well as the
	// version: a second registration at one version carries what Dispatch showed when it ran, so a
	// retry of one read stays one fact while a new read — a review or a version since — is a new
	// fact the handlers see. It names what the read found of Dispatch's hash gate as well
	// (dispatch.Approval.DigestFound), so a read whose only change is the digest Dispatch filled
	// since is a new fact, while a read of a Dispatch that sends no digest field keeps the id it
	// always had. The
	// ancestor's document is read too, and moves on no event of the root's, so the id names what
	// was read of it: the basis document, its version and the request a pending basis waits on,
	// and the ancestor the view fact names. A registration with no basis
	// after one with a basis at the same version and sequence is a new fact, not a duplicate that
	// answers 200 and changes nothing. The record is read as well: the id names how many times the
	// step's basis has moved (record.DesignGate.BasisMoves, stepBasisMoves), so a call made
	// again over a step whose basis a registration has moved since, as a registration with no basis
	// over a step a pending basis left waiting, or one on that pending basis again after the wait
	// ended, is a new fact the handlers apply, while a call made again over a step whose basis its
	// first attempt left as it was stays one.
	var basisMoves int
	if basisMoves, ok = s.stepBasisMoves(w, r, req.Issue, step); !ok {
		return
	}
	id := fmt.Sprintf("gate:%s:%d:%s:%s:%d:%d", req.Issue, recorded.Generation, step, artifactID, req.Version, since) + approval.DigestFound()
	if fact.Basis != nil {
		id += fmt.Sprintf(":basis:%s:%d", fact.Basis.ArtifactID, fact.Basis.Version)
		if fact.Basis.Pending != nil {
			id += ":pending:" + fact.Basis.Pending.Ask
		}
	}
	if fact.ViewOf != "" {
		id += ":view-of:" + fact.ViewOf
	}
	if basisMoves > 0 {
		id += fmt.Sprintf(":basis-moves:%d", basisMoves)
	}
	if s.gateRead != nil {
		s.gateRead(r.Context(), req.Issue)
	}
	s.applyFact(w, r, id, fact, GateRegisterResponse{})
}

// stepBasisMoves is how many times the basis of step of issue has moved in its generation, as
// the record shows it now (record.DesignGate.BasisMoves), zero for a step with no row, which a
// register_gate fact's id names (gateRegister). A failed read refuses the call with
// RECORD_UNAVAILABLE and records nothing.
func (s *server) stepBasisMoves(w http.ResponseWriter, r *http.Request, issue string, step record.DesignStep) (int, bool) {
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the design gate of "+issue)
		return 0, false
	}
	var moves int
	if err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := s.records.GatesOf(ctx, tx, issue)
		moves = gates[step].BasisMoves
		return err
	}); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the design gate of "+issue)
		return 0, false
	}
	return moves, true
}

// registeredStep is the design-gate step a registration records, from the step the call named and
// the steps the deployment gates.
//
// A deployment that gates no step records the step spec and the registration opens it at once,
// whatever step the call named: no person approves anything there, so the step the call names
// decides nothing. A deployment that gates one step takes a call that names none as that step,
// which is every call a one-step deployment's architect makes. A deployment of several steps
// needs the call to say which one it registers, since the document alone would leave the daemon
// guessing.
//
// A deployment that gates spec and not criteria also takes criteria, for the root's Verification
// document (record.TakesStep): that step is not one every root must register, and a root that
// registers it is held on it as on the spec (record.TreeSteps), so one approval of both documents
// opens the tree. Any other step the deployment does not gate is refused.
func (s *server) registeredStep(w http.ResponseWriter, r *http.Request, named record.DesignStep) (record.DesignStep, bool) {
	switch {
	case len(s.steps) == 0:
		return record.DesignStepSpec, true
	case named == "" && len(s.steps) == 1:
		return s.steps[0], true
	case named == "":
		s.writeFailure(w, r, http.StatusBadRequest, "GATE_STEP_REQUIRED", fmt.Sprintf(
			"this deployment gates the design-gate steps %s; name the step this document is for", stepNames(s.steps)))
		return "", false
	case !record.TakesStep(s.steps, named):
		s.writeFailure(w, r, http.StatusConflict, "GATE_STEP_NOT_CONFIGURED", fmt.Sprintf(
			"this deployment does not gate the design-gate step %s; it gates %s", named, stepNames(s.steps)))
		return "", false
	}
	return named, true
}

// stepNames is steps as a refusal names them, in the order the deployment gates them.
func stepNames(steps []record.DesignStep) string {
	return strings.Join(record.StepNames(steps), ", ")
}

// stepDocument says whether document is the one the step records of its issue (stepRecords).
func stepDocument(step record.DesignStep, document dispatch.Approval) bool {
	return stepRecords(step, document.Primary, document.Role)
}

// stepRecords says whether a document that is its issue's primary document or not (primary) and
// plays role beside it is the one step records of its issue: the issue's primary document for
// spec, and its Verification document for criteria. It is the one statement of that binding,
// which a registration's document (stepDocument) and the parts a view is read by (documentPart)
// both read.
func stepRecords(step record.DesignStep, primary bool, role string) bool {
	switch step {
	case record.DesignStepSpec:
		return primary
	case record.DesignStepCriteria:
		return role == dispatch.ArtifactRoleVerification
	}
	return false
}

// gateIssue reads the issue a registration is for as Dispatch shows it: its latest event sequence,
// its parent and its documents. A failed read records nothing, so the architect's register_gate
// retries.
func (s *server) gateIssue(w http.ResponseWriter, r *http.Request, issue string) (dispatch.Issue, bool) {
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return dispatch.Issue{}, false
	}
	current, err := s.dispatch.IssueRow(r.Context(), issue)
	if err != nil {
		s.refuseFailedRead(w, r, &readFailure{what: issue, err: err})
		return dispatch.Issue{}, false
	}
	return current, true
}

// documentOfIssue refuses a document the issue does not carry, as the shipped daemon does: an
// already-approved document of any other issue would otherwise open this gate, or give this issue
// another issue's plan. A failed read records nothing, so the architect's operation, which the
// refusal names, retries. It returns the approval it read.
//
// For register_gate this is the one read of the root's document's approval, which
// intake.ReadApproval and registrationBasis both take, so it logs here, once, right after the read
// and before any check refuses the call, an approval it shows that Dispatch does not record as a
// person's (intake.RefusedApproval), with read `approval`. A document Dispatch does not have shows
// no review and logs nothing. register_plan decides nothing on who approved, so its read logs
// nothing.
func (s *server) documentOfIssue(w http.ResponseWriter, r *http.Request, artifactID, issue, operation string) (dispatch.Approval, bool) {
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return dispatch.Approval{}, false
	}
	approval, err := s.dispatch.Approval(r.Context(), artifactID)
	if err == nil && operation == "register_gate" {
		intake.LogRefusedApproval(s.log, artifactID, approval, "read", "approval")
	}
	switch {
	case dispatch.Missing(err), err == nil && approval.IssueKey != issue:
		s.writeFailure(w, r, http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE", fmt.Sprintf("%s is not a document of %s", artifactID, issue))
		return dispatch.Approval{}, false
	case err != nil:
		s.refuseDispatchRead(w, r, artifactID, operation)
		return dispatch.Approval{}, false
	}
	return approval, true
}

// childTodoRoute is set_child_todo as its status write names it, and its answer to Dispatch's
// ISSUE_CHANGED: the child changed after the request read it, so nothing was written.
var childTodoRoute = statusWriteRoute{name: "set_child_todo", changed: func(reading dispatch.Issue) string {
	return fmt.Sprintf("%[1]s changed in Dispatch after this request read it at sequence %[2]d, so it was not written todo. "+
		"Read %[1]s again (dispatch read --issue %[1]s) and call set_child_todo again.", reading.Key, reading.LastSeq)
}}

// childTodo is set_child_todo: an architect sets a child of its tree todo, so the daemon starts it
// as the waiting line, its links and its gate allow. It reads the state childstep.Todo decides on —
// the child from Dispatch, the child's Dispatch chain up to the tree (treeChain, which refuses an
// issue outside the tree), the child's record and the tree's records — and makes the effects the
// step names: the adoption of a child recorded as a root that queued in admission (adoptChild),
// the todo write at the request's own reading (setDispatchStatus) recorded from that write
// (recordOwnStatusWrite), or the record of a child already todo that the daemon holds no record
// of (observeTodoChild). The record of a written child is not the call's to fail: the write's event
// records it. It answers from the record route's view of the child (recordState), whose why is the
// one read_record reads.
func (s *server) childTodo(w http.ResponseWriter, r *http.Request) {
	var req ChildRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok || !s.issueOfOwnProject(w, r, req.Issue) {
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	read := s.cachedIssueReader(childTodoRoute.name)
	child, found := read(w, r, req.Issue)
	if !found {
		return
	}
	var below []string
	if req.Issue != grant.Tree {
		if below, ok = s.treeChain(w, r, req.Issue, child, grant.Tree, read); !ok {
			return
		}
	}
	recorded, members, err := s.childAndTree(r.Context(), req.Issue, grant.Tree)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the records of "+req.Issue+" and its tree")
		return
	}
	state := childstep.TodoState{GrantIssue: grant.Issue, Tree: grant.Tree, Child: childstep.Reading{Key: child.Key, Status: child.Status},
		Below: below, Members: stepMembers(members)}
	if recorded != nil {
		own := stepMember(*recorded)
		state.Record = &own
	}
	effects, refusal := childstep.Todo(state)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if effects.Adopt && !s.adoptChild(w, r, grant.Tree, child) {
		return
	}
	status := child.Status
	switch {
	case effects.Write:
		written, ok := s.setDispatchStatus(w, r, childTodoRoute, callerOf(grant), child, "todo", claim.RoleArchitect, "")
		if !ok {
			return
		}
		status = written.Status
		if failure := s.recordOwnStatusWrite(r.Context(), written, claim.RoleArchitect, ""); failure != nil {
			s.log.Warn("api: set_child_todo wrote a child todo, but the record did not take the write; the write's event will record it",
				"issue", child.Key, "code", failure.code, "reason", failure.message)
		}
	case effects.Observe:
		if !s.observeTodoChild(w, r, child) {
			return
		}
	}
	view, held, _, ok := s.recordState(w, r, child.Key, nil, "")
	if !ok {
		return
	}
	var why *childstep.Why
	if view.Why != nil {
		why = &childstep.Why{State: string(view.Why.State), Reason: view.Why.Reason}
	}
	answer := childstep.TodoAnswer(child.Key, status, childstep.View{Recorded: held, Phase: view.Phase, Why: why})
	response := ChildTodoResponse{Issue: answer.Issue, Status: answer.Status, Running: answer.Running}
	if answer.Why != nil {
		response.Why = &WhyView{State: WhyState(answer.Why.State), Reason: answer.Why.Reason}
	}
	s.writeAnswer(w, r, AnswerChildTodo, http.StatusOK, response)
}

// stepMember is issue as the child steps read it (childstep.Member).
func stepMember(issue record.Issue) childstep.Member {
	member := childstep.Member{Key: issue.Key, Tree: issue.Tree, Phase: issue.Phase, Status: issue.Status}
	if issue.Parent != nil {
		member.Parent = *issue.Parent
	}
	return member
}

// stepMembers is members as the child steps read them.
func stepMembers(members []record.Issue) []childstep.Member {
	read := make([]childstep.Member, len(members))
	for i, member := range members {
		read[i] = stepMember(member)
	}
	return read
}

// treeChain walks the Dispatch parent chain of key, as read shows it (issue), up to tree, the
// architect's, and answers the ancestors it passed below tree, nearest first: the membership of an
// issue the record cannot answer for, since it holds a child only once the child is todo. It is
// the one walk set_child_todo (childTodo) and register_plan (planOwner) make, reading each
// ancestor through read, which answers its own failures. A chain that ends, or comes round on
// itself, before tree is answered 403 ISSUE_OUTSIDE_TREE.
//
// The walk ends before the first ancestor of another project than key's, by the one rule for the
// project of a key (claim.KeyOfProject), as the daemon's own read of a queued root's chain does
// (daemon's chainOf): that ancestor's own project's daemon runs its tree, so an issue under it is at
// the top of a tree of its own, outside every tree above it, and an issue of another project is in
// no tree of this one. That end is answered 403 ISSUE_OUTSIDE_TREE too, and its message says why
// and what runs the issue: it names that ancestor, the issue at the top of a tree of its own just
// below it (key, or the last ancestor the walk passed) and key's project (claim.ProjectOfKey), whose
// daemon runs that tree once that issue has the legion label and is todo.
func (s *server) treeChain(w http.ResponseWriter, r *http.Request, key string, issue dispatch.Issue, tree string, read issueReader) (below []string, ok bool) {
	project := claim.ProjectOfKey(key)
	var why string
	for parent := issue.Parent; parent != nil && *parent != key && !slices.Contains(below, *parent); {
		if !claim.KeyOfProject(project, *parent) {
			top, under := key, "its parent "+*parent+" is of another project"
			if len(below) > 0 {
				top = below[len(below)-1]
				under = fmt.Sprintf("it is under %s, whose parent %s is of another project", top, *parent)
			}
			why = fmt.Sprintf(": %s, so %s is at the top of a tree of its own, which the daemon of its own project, %s, runs once %s has the legion label and is todo",
				under, top, project, top)
			break
		}
		if *parent == tree {
			return below, true
		}
		below = append(below, *parent)
		ancestor, found := read(w, r, *parent)
		if !found {
			return nil, false
		}
		parent = ancestor.Parent
	}
	s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", fmt.Sprintf("%s is outside the architect tree %s%s", key, tree, why))
	return nil, false
}

// issueReader reads one issue for a request, answering its own failures.
type issueReader func(w http.ResponseWriter, r *http.Request, key string) (dispatch.Issue, bool)

// cachedIssueReader reads each issue from Dispatch once per request: the membership walk reads a
// child and its ancestors up to the tree root.
//
// An issue whose read fails (dispatch.Client.IssueRow), other than one Dispatch says does not
// exist, is read from the project's listing instead, once per request (listedIssues). The read of
// one issue can fail while the listing, which the daemon's boot reads in full, still carries the
// issue, and an operation needs only what the listing carries: the status, the parent chain, the
// blockers and the issue's sequence. An issue the listing does not carry either is a failed read,
// answered 502 with both errors and the operation, which retries.
func (s *server) cachedIssueReader(operation string) issueReader {
	seen := map[string]dispatch.Issue{}
	var listed map[string]dispatch.IssueSummary
	var listErr error
	return func(w http.ResponseWriter, r *http.Request, key string) (dispatch.Issue, bool) {
		if issue, read := seen[key]; read {
			return issue, true
		}
		issue, err := s.dispatch.IssueRow(r.Context(), key)
		switch {
		case dispatch.Missing(err):
			s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", fmt.Sprintf("%s is not a Dispatch issue", key))
			return dispatch.Issue{}, false
		case err != nil:
			if listed == nil && listErr == nil {
				listed, listErr = s.listedIssues(r.Context())
			}
			summary, inListing := listed[key]
			if !inListing {
				listing := "does not carry it"
				if listErr != nil {
					listing = fmt.Sprintf("failed too (%v)", listErr)
				}
				s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch read of %s failed (%v), and the project listing %s; retry %s", key, err, listing, operation))
				return dispatch.Issue{}, false
			}
			s.log.Warn("api: Dispatch's read of an issue failed, so the architect's operation read it from the project listing", "issue", key, "operation", operation, "error", err)
			issue = summary.Issue()
		}
		seen[key] = issue
		return issue, true
	}
}

// listedIssues is Dispatch's listing of the daemon's project, by key.
func (s *server) listedIssues(ctx context.Context) (map[string]dispatch.IssueSummary, error) {
	summaries, err := s.dispatch.ListIssues(ctx, s.dispatchProject, nil)
	if err != nil {
		return nil, err
	}
	listed := make(map[string]dispatch.IssueSummary, len(summaries))
	for _, summary := range summaries {
		listed[summary.Key] = summary
	}
	return listed, nil
}

// adoptChild moves child into tree: a root that queued in admission (its own tree) before a person
// made it a child of tree, which no Dispatch event moves (admit's recordObservation keeps a
// recorded tree). It applies one ChildAdoption fact, under the Dispatch parent the request read,
// and admission adopts the child or refuses the fact, writing nothing: a refusal is the answer.
// The blocked-by links travel with the fact, since admission cannot read Dispatch under the fact
// lock and its mirror of them can be older than this request's read.
func (s *server) adoptChild(w http.ResponseWriter, r *http.Request, tree string, child dispatch.Issue) bool {
	adopted := intake.AdoptedChild{Issue: child.Key, Parent: intake.ObservedIssue(child).Parent, Status: child.Status, BlockedBy: child.BlockedBy, Seq: child.LastSeq}
	result, err := s.apply(r.Context(), "api", requestFactID("children/adopt"), intake.ChildAdoption{Tree: tree, Children: []intake.AdoptedChild{adopted}})
	if err != nil {
		s.logRequestFailure(r, err, "api: adopt a child into its tree", "issue", child.Key, "tree", tree)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not adopt "+child.Key)
		return false
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return false
	}
	return true
}

// observeTodoChild records child, which Dispatch shows todo and the daemon records nowhere, as the
// workflow records a child from its todo event: a child set todo before its parent was recorded
// had that event already, and Dispatch makes no event for a status an issue already has. The view
// applies at the child's own Dispatch sequence, and only while the child stays unrecorded
// (intake.DispatchIssue.Observed). A repository read that fails is answered, and a later call
// applies the view again.
func (s *server) observeTodoChild(w http.ResponseWriter, r *http.Request, child dispatch.Issue) bool {
	observed := intake.ObservedIssue(child)
	if s.prepare != nil {
		prepared, err := s.prepare(r.Context(), observed)
		var later *intake.RetryLater
		switch {
		case errors.As(err, &later):
			s.writeFailure(w, r, http.StatusConflict, "REPOSITORY_READ_BACKOFF", fmt.Sprintf("%s: %v; retry set_child_todo after %s", child.Key, err, later.After))
			return false
		case err != nil:
			s.writeFailure(w, r, http.StatusBadGateway, "REPOSITORY_READ_FAILED", fmt.Sprintf("could not read the repository of %s: %v; retry set_child_todo", child.Key, err))
			return false
		}
		observed = prepared
	}
	if _, err := s.apply(r.Context(), "api", requestFactID("children/todo"), observed); err != nil {
		s.logRequestFailure(r, err, "api: record a child already todo", "issue", child.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not record "+child.Key)
		return false
	}
	return true
}

// phaseBackward applies a backward move: a phase worker's on its own issue (the grant's), or an
// architect's on an issue it owns (architectOwns, as sign_off), named by the request, from
// accepting. The workflow decides whether the requester runs the phase (BACKWARD_REFUSED), so a
// move it applies ends the requester's own step — the worker's phase, or accepting, the owning
// architect's — which apply waits for the requester's stream before. A phase worker acts as the
// role of the running step its claim's agent works, carrying that role's served entry
// (intake.BackwardMove.PhaseEntry), which the workflow holds to the worker's phases row under the
// fact's lock, since the phase can be handed to the role again between the turn's decision and the
// fact; an architect's carries the run of accepting its read found (intake.BackwardMove.Entry),
// which the workflow holds to the run that stands.
func (s *server) phaseBackward(w http.ResponseWriter, r *http.Request) {
	var req PhaseBackwardRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID},
		field{"to", string(req.To)},
		field{"reason", req.Reason},
	) {
		return
	}
	if !validPhase(req.To) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_PHASE", "to is not a phase")
		return
	}
	// returnTo names a step by its place; which step it may name is the workflow's to judge against
	// the task's steps, as for a failed step's returnTo.
	returnTo := 0
	if req.ReturnTo != nil {
		if returnTo = *req.ReturnTo; returnTo < 1 {
			s.writeFailure(w, r, http.StatusBadRequest, "INVALID_RETURN_TO", fmt.Sprintf(
				"returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", returnTo))
			return
		}
	}
	if req.Issue != "" && !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller && grant.Role == claim.RoleArchitect {
		if !s.requireFailureFields(w, r, field{"issue", req.Issue}) {
			return
		}
		architect, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
		if !ok || !s.architectOwns(w, r, architect, recorded, "request_backward_move") {
			return
		}
		entry, ok := s.openStep(w, r, req.Issue, recorded.Generation, req.Task)
		if !ok {
			return
		}
		s.applyFact(w, r, requestFactID("phase/backward"),
			intake.BackwardMove{Issue: req.Issue, Requester: claim.RoleArchitect, To: req.To, Reason: req.Reason, ReturnTo: returnTo,
				By: architect.Claim, Generation: recorded.Generation, Entry: entry, Task: req.Task}, PhaseBackwardResponse{})
		return
	}
	grant, ok = s.phaseWorkerGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	if req.Issue != "" && req.Issue != grant.Issue {
		s.writeFailure(w, r, http.StatusBadRequest, "ISSUE_NOT_GRANTS", fmt.Sprintf("a phase worker moves only its own issue %s, not %s", grant.Issue, req.Issue))
		return
	}
	// A phase worker's move is of the task of the step its claim's agent runs, which the route
	// reads rather than takes from the request, for a plan of any count of tasks: a task the
	// request names must be that one. A run with no plan rows holds no task, so a task the request
	// names there is refused before any fact, as the workflow refuses it (TaskOfNoPlan).
	task, role, planned, err := s.taskOfAgent(r.Context(), grant.Issue, grant.Claim)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if req.Task != "" && req.Task != task {
		switch {
		case !planned:
			refusal := intake.TaskOfNoPlan(grant.Issue, req.Task)
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		case task == "":
			s.writeFailure(w, r, http.StatusBadRequest, "TASK_NOT_GRANTS", fmt.Sprintf("a phase worker moves only the task of its own step of %s, and its agent runs no step of %s, so not %q", grant.Issue, grant.Issue, req.Task))
		default:
			s.writeFailure(w, r, http.StatusBadRequest, "TASK_NOT_GRANTS", fmt.Sprintf("a phase worker moves only the task of its own step of %s, %q, not %q", grant.Issue, task, req.Task))
		}
		return
	}
	if role == "" {
		role = grant.Role
	}
	var entry int64
	if machine, running := s.supervisor.Machine(grant.Claim); running {
		entry = machine.Claim().ServingEntry(role)
	}
	s.applyFact(w, r, requestFactID("phase/backward"),
		intake.BackwardMove{Issue: grant.Issue, Requester: role, To: req.To, Reason: req.Reason, ReturnTo: returnTo, By: grant.Claim, PhaseEntry: entry, Task: task}, PhaseBackwardResponse{})
}

// taskOfAgent reads the task and immutable role of the claim's stored run. It also reports
// whether this generation has a plan, so an unplanned issue keeps its existing move behavior.
func (s *server) taskOfAgent(ctx context.Context, key string, token claim.Token) (string, claim.Role, bool, error) {
	var task string
	var role claim.Role
	var planned bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil || stored == nil {
			return err
		}
		planned = true
		run, ran, err := s.records.RunOfClaim(ctx, tx, key, issue.Generation, token)
		if err != nil {
			return err
		}
		if ran {
			task, role = run.Ref.Task().String(), run.Role
		}
		return nil
	})
	return task, role, planned, err
}

func (s *server) phaseRetry(w http.ResponseWriter, r *http.Request) {
	var req PhaseRetryRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID},
		field{"issue", req.Issue},
		field{"decision", string(req.Decision)},
	) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	if req.Decision != intake.RetryDecision && req.Decision != intake.EscalateDecision {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_DECISION", "decision must be retry or escalate")
		return
	}
	grant, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
	if !ok || !s.architectOwns(w, r, grant, recorded, "retry_or_escalate") {
		return
	}
	s.applyFact(w, r, requestFactID("phase/retry"),
		intake.RetryOrEscalate{Issue: req.Issue, Decision: req.Decision, Reason: req.Reason, By: grant.Claim, Generation: recorded.Generation, Task: req.Task}, PhaseRetryResponse{})
}

// signOff is the owning architect's sign-off of an issue in accepting. A sign-off that accepts the
// issue, moving it into retro, or into merging on the line of the retro beside the merge, writes
// retro, the status of both, in Dispatch before the daemon records it
// (acceptStatus): so the acceptance this sign-off makes is in Dispatch before the daemon records
// it, another project's daemon refuses a registration on the issue (register_gate's
// BASIS_ACCEPTED) from that moment, and Dispatch refuses the write while a child of another
// project is open under the issue, also one filed after the last controller tick: the two checks
// on an ancestor's acceptance hold across projects too. A sign-off whose plan moves the issue to a
// later step, a tester's or a reviewer's, accepts nothing, so it writes nothing ahead and is
// applied as any fact.
func (s *server) signOff(w http.ResponseWriter, r *http.Request) {
	var req SignOffRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	grant, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
	if !ok || !s.architectOwns(w, r, grant, recorded, "sign_off") {
		return
	}
	entry, ok := s.openStep(w, r, req.Issue, recorded.Generation, req.Task)
	if !ok {
		return
	}
	fact := intake.SignOff{Issue: req.Issue, By: grant.Claim, Generation: recorded.Generation, Entry: entry, Task: req.Task}
	var judge acceptJudge
	if s.acceptance != nil {
		judge = func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, bool, error) {
			return s.acceptance.SignOffRefusal(ctx, tx, fact)
		}
	}
	s.acceptStatus(w, r, acceptAct{act: "sign_off", issue: req.Issue, status: "retro", judge: judge, written: s.signOffWritten,
		route: "signoff", fact: fact, response: SignOffResponse{}})
}

// closeRoot ends the architect's tree while its root has started no phase — admitted, or waiting
// on a person (workflow's closeRoot): the root's own architect only, with a reason Dispatch takes
// as a message. It writes done in Dispatch before the daemon records the close (acceptStatus), as
// signOff writes retro, so Dispatch refuses it while a child of another project is open.
func (s *server) closeRoot(w http.ResponseWriter, r *http.Request) {
	var req RootCloseRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"reason", req.Reason}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	fact := intake.CloseRoot{Issue: req.Issue, Reason: req.Reason}
	// The route writes done, and then the close's own status row posts the reason on the issue,
	// which Dispatch takes on a closed issue, and finds done already written (the outbox's status
	// row). Dispatch refuses a body past the bounds it publishes, so a reason it would refuse is
	// refused here, before anything is written or recorded. Refused on the post instead, the
	// reason would be on no issue while Dispatch and the daemon's record both read done. The text
	// measured is the post the outbox makes, not the reason alone (record.LongestPost), and the
	// reader is the server's own, so the daemon refuses exactly what Dispatch refuses
	// (dispatchbody.Check). That one read answers the ask block too: the post's marker is an
	// HTML comment, which the document parser refuses, and the server reads a refused body for the
	// card its reader would draw all the same (pmdoc.FindDecisionCard).
	if over := dispatchbody.Check(record.LongestPost(fact.Message())); over != nil {
		// What the reason is refused for decides what the architect does about it. An ask block
		// is refused however short the reason is, since a question in a message is one nobody can
		// answer, so the refusal names the block as the cause and where the question belongs
		// rather than asking for a shorter reason.
		if dispatchbody.IsDecisionBlock(over) {
			s.writeFailure(w, r, http.StatusBadRequest, "CLOSE_REASON_DECISION_BLOCK",
				fmt.Sprintf("the reason holds an ask block, and the close posts the reason on the issue as a message, where nobody can answer one: %s; the close was not applied, so close again with a reason that states the decision rather than asking for it", over))
			return
		}
		s.writeFailure(w, r, http.StatusBadRequest, "CLOSE_REASON_TOO_LONG",
			fmt.Sprintf("the reason makes a message Dispatch refuses: %s; shorten it", over))
		return
	}
	grant, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
	if !ok || !s.rootArchitectOf(w, r, grant, recorded, closeRootRoute) {
		return
	}
	fact.By, fact.Generation = grant.Claim, recorded.Generation
	var judge acceptJudge
	if s.acceptance != nil {
		judge = func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, bool, error) {
			refusal, err := s.acceptance.CloseRootRefusal(ctx, tx, fact)
			return refusal, true, err
		}
	}
	s.acceptStatus(w, r, acceptAct{act: "close_root", issue: req.Issue, status: record.DoneStatus, judge: judge, route: "roots-close",
		fact: fact, response: EmptyResponse{}})
}

// acceptJudge is the workflow's judgement of an acceptance's fact (acceptAct.judge).
type acceptJudge func(ctx context.Context, tx pgx.Tx) (refusal *intake.Refusal, writes bool, err error)

// acceptAct is one of the two acts that accept or close an issue, as acceptStatus carries it
// out: act names it in a refusal (sign_off, close_root); status is what it writes in Dispatch
// (retro, done); judge is the workflow's judgement of its fact as the daemon records the issue now
// (the refusal, and whether the act writes status ahead of its fact), nil to judge nothing and
// write (a server built with no workflow); written is the test seam told once the status is
// written (AfterSignOffStatusWrite), nil for none; route names its fact's id; fact is the fact it
// applies; and response is its answer.
type acceptAct struct {
	act, issue, status, route string
	judge                     acceptJudge
	written                   func(ctx context.Context, issue string)
	fact                      intake.Fact
	response                  any
}

// acceptStatus writes the status of an acceptance in Dispatch before the daemon records it:
//
//  1. It takes the issue's lock as an acceptance (issuelock.Locks.Accept), the one the outbox's
//     status rows take and the status repair asks of, and holds it to its end. A second sign_off
//     or close_root of the issue reads Dispatch only once this one has settled, and never reads
//     this one's write as the status to write back; no status row of the issue writes between
//     this act's write and its fact, and a row queued before reads the record as the fact left
//     it; and the status repair leaves the issue alone while this act stands between the two.
//  2. It reads the status Dispatch shows the issue in, and then, in one read-only transaction, the
//     daemon's record of the issue and the workflow's judgement of the act's fact (a.judge), the
//     fences of the architect's request among it (its claim, generation and run), answering the
//     workflow's refusal before anything is written; a read of the record, the judgement's
//     included, that fails is answered 500 RECORD_UNAVAILABLE, and nothing is written. Where
//     the judgement says the act writes no status ahead (a sign-off its plan moves to a later
//     step), the fact is applied as any fact, and nothing more is done in Dispatch here. Where
//     Dispatch shows a status the record has not taken (moveNotTaken), a person's close or park
//     whose event the consumer has not applied yet, nothing is written over it and the act is
//     answered 409 ISSUE_CHANGED: written over, a close would be reopened as the act's status,
//     and the close's own event, once applied, would take the record out of the workflow while
//     Dispatch kept that status, which the status repair, reading only issues in the workflow,
//     would never put back.
//  3. It records, before each request it sends, the request's row of the daemon's fenced status
//     writes, with no asker, under the request's key (record.Store.RecordOwnWriteAsker): so the
//     request's event takes no route's asker. Where another write's row holds that reading, a write
//     that has not settled, it fences that write (writeAtRead, intake.FenceOwnWrite) and reads
//     again; a fence that cannot be posted, and a read after it that fails, are answered 502
//     DISPATCH_FAILED naming that fence or that read, whatever code it carries, and nothing is
//     written or recorded. A row that cannot be recorded is answered 500 RECORD_UNAVAILABLE, and
//     nothing is written or recorded. Dispatch's verdict refusing the request drops the row; its
//     event, once applied, takes it otherwise. It then queues the request's set-back (queueSetBack):
//     the status step 2 read written back over a.status, observed at the sequence the request is
//     fenced on. The fact, taken, drops it in its own transaction; every end that leaves the write
//     unsettled or unrecorded leaves it standing, for the outbox to run once this act releases the
//     issue's lock: a daemon that stopped between the write and the fact, an answer Dispatch never
//     settled, and a write back that was not made or that Dispatch did not settle. A set-back that
//     cannot be queued is answered 500 RECORD_UNAVAILABLE: its request is not sent, and nothing is
//     written or recorded.
//  4. It writes a.status with refuse_open_foreign_children (dispatch.Client.SetAcceptanceStatus),
//     at the sequence of the read of step 2, under an Idempotency-Key of the request's own
//     (sendAcceptance), and reads Dispatch's answer as the agents' client reads a keyed answer
//     (dispatch.KeyedVerdict). An answer that settles nothing is sent again under the same key and
//     bytes; Dispatch's keyed layer answers a repeat with how the first attempt ended, and never
//     commits an attempt whose key a repeat took over. Dispatch refuses the write while a child of
//     another project is open under the issue, under the lock every parent write takes, so no
//     child is filed between its check and its write (FOREIGN_CHILD_OPEN); where its parent status
//     rule is on, it refuses a done over any child not done first (PARENT_STATUS_CONFLICT). Either
//     refusal is answered 409 SIGNOFF_CHILD_OPEN, naming each child that holds the act
//     (foreignChildOpenRefusal), and nothing is written or recorded. Where someone moved the
//     issue since that read, nothing is written over the move, and the act is answered 409
//     ISSUE_CHANGED naming the status Dispatch shows now; an event that kept the status has the act
//     send a new request, under a new key, at a fresh read's sequence, and a fresh read that fails
//     is answered 502 DISPATCH_FAILED as that read's failure, not as a refusal of the write. A write
//     Dispatch did not settle within the act is answered 502, its set-back left to the outbox; any
//     other refusal of Dispatch's is answered 502 under its code, or DISPATCH_FAILED where it
//     names none, naming the next step.
//  5. It tells the test seam, if any, and applies the act's fact. From the write on, the act runs
//     on a context its caller's going away does not cancel: a write that may have landed in
//     Dispatch is the daemon's to record, or to write back, whoever is still listening.
//  6. A fact the workflow refuses, or that fails, leaves Dispatch showing an acceptance the daemon
//     does not record, so the status read in step 2 is written back over the act's own write, and
//     over nothing written after it (writeBack), and the refusal is answered, or 500
//     FACT_APPLY_FAILED for the failure, each naming a write back that could not be made or that
//     Dispatch did not settle, which may have landed. That read is the one to write back, not the
//     status of the phase the issue stands in (workflow.PhaseStatus), which is none for admitted
//     and awaiting_person, the two phases close_root takes.
//
// So the acceptance or the close that sign_off or close_root makes is in Dispatch before the
// daemon records it, and every other project's daemon reads it so. The judgement of step 2 can
// pass and the fact's own refuse, when the record moves between the two; the write back covers
// that window, and step 3's set-back covers a write back that could not be made or did not settle.
func (s *server) acceptStatus(w http.ResponseWriter, r *http.Request, a acceptAct) {
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	defer s.issueLocks.Accept(a.issue)()
	shown, err := s.dispatch.IssueRow(r.Context(), a.issue)
	if err != nil {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
			fmt.Sprintf("the Dispatch read of %s before its %s failed, so nothing was written or recorded: %v; retry %s", a.issue, a.act, err, a.act))
		return
	}
	recorded, refusal, writes, err := s.readAndJudge(r.Context(), a.issue, a.judge)
	if err != nil {
		s.log.Error("api: an acceptance's record could not be read to judge it; nothing was written or recorded", "issue", a.issue, "act", a.act, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("the daemon could not read its record of %s to judge this %s, so nothing was written or recorded. The daemon's log names the cause; retry %s", a.issue, a.act, a.act))
		return
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if !writes {
		// The act moves the issue to a step that is no acceptance, so Dispatch is not told of one:
		// the fact's own status row writes that step's status once the fact is taken.
		s.applyFact(w, r, requestFactID(a.route), a.fact, a.response)
		return
	}
	if recorded != nil && moveNotTaken(*recorded, shown) {
		mover, err := s.statusMoverSince(r.Context(), a.issue, recorded.LastDispatchSeq)
		if err != nil {
			s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
				fmt.Sprintf("Dispatch shows %s %s, past what the daemon's record took, and its events after sequence %d could not be read to tell whose move that is, so nothing was written or recorded: %v; retry %s",
					a.issue, shown.Status, recorded.LastDispatchSeq, err, a.act))
			return
		}
		if mover != nil {
			s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", fmt.Sprintf("Dispatch shows %s %s at sequence %d, a move %s made at sequence %d that the daemon has not taken yet: its record last took sequence %d, "+
				"which showed %s, and holds the issue at %s. So the %s write was not made over that move and nothing was recorded; once read_record shows the move, "+
				"make the %s again only where it still stands for it",
				a.issue, shown.Status, shown.LastSeq, cmp.Or(mover.Actor.Name(), "someone Dispatch does not name"), mover.Seq, recorded.LastDispatchSeq,
				recorded.DispatchStatus, recorded.Status, a.status, a.act))
			return
		}
	}
	// The write may land in Dispatch however the call to it ends, so from here the act is finished
	// whether or not its caller is still there: a caller that went away does not leave Dispatch
	// showing a status the daemon neither records nor settles. Each Dispatch call is bounded by
	// the client's own timeout, and the fact's wait for the requester's stream by its own bound
	// (apply).
	ctx := context.WithoutCancel(r.Context())
	written, pending, now, err := s.sendAcceptance(ctx, a, shown)
	if children, open := dispatch.ForeignChildrenOpen(err); open {
		s.writeFailure(w, r, http.StatusConflict, "SIGNOFF_CHILD_OPEN", foreignChildOpenRefusal(a, children, err))
		return
	}
	var dispatchError *dispatch.Error
	switch {
	case errors.Is(err, intake.ErrOwnWriteUnrecorded):
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("could not record the %s write of %s's %s before it, so nothing was written or recorded: %v; retry %s", a.status, a.issue, a.act, err, a.act))
		return
	case errors.Is(err, errQueueSetBack):
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("could not queue the set-back of the %s of %s before its %s write, so nothing was written or recorded: %v; retry %s", a.act, a.issue, a.status, err, a.act))
		return
	case errors.Is(err, errUnsettled):
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
			fmt.Sprintf("Dispatch did not settle the %s write of %s's %s (%v), so nothing was recorded. The daemon fences that write once Dispatch answers, and writes %s back if it landed; retry %s",
				a.status, a.issue, a.act, err, shown.Status, a.act))
		return
	case errors.Is(err, errStatusMoved):
		s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", fmt.Sprintf("Dispatch shows %s %s, moved since this %s read it at %s, so the %s write was not made over that move and nothing was recorded; "+
			"read the issue, and make the %s again only where it still stands for it", a.issue, now.Status, a.act, shown.Status, a.status, a.act))
		return
	case errors.Is(err, errChangedUnderEachRead):
		s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", fmt.Sprintf("%s changed in Dispatch under each of the %d %s writes of its %s, so none was made and nothing was recorded; retry %s",
			a.issue, statusWriteAttempts, a.status, a.act, a.act))
		return
	case errors.Is(err, errRereadFailed):
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
			fmt.Sprintf("the Dispatch read of %s after Dispatch refused the %s write of its %s (ISSUE_CHANGED) failed, so nothing was written or recorded: %v; retry %s", a.issue, a.status, a.act, err, a.act))
		return
	case errors.Is(err, errFenceUnposted):
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
			fmt.Sprintf("another status write holds the reading of %s that the %s write of its %s is due at, and the daemon could not post the message that fences that write, so nothing was written or recorded: %v; retry %s",
				a.issue, a.status, a.act, err, a.act))
		return
	case errors.Is(err, errRereadAfterHeld):
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
			fmt.Sprintf("the Dispatch read of %s after another status write held the reading that the %s write of its %s was due at failed, so nothing was written or recorded: %v; retry %s",
				a.issue, a.status, a.act, err, a.act))
		return
	case errors.As(err, &dispatchError):
		// Dispatch's message is one clause of the sentence, so a period closing it is dropped.
		s.writeFailure(w, r, http.StatusBadGateway, cmp.Or(dispatchError.Code, "DISPATCH_FAILED"),
			fmt.Sprintf("Dispatch refused the %s write of %s's %s, so nothing was recorded: %s; read the issue, and make the %s again only once that cause is gone",
				a.status, a.issue, a.act, strings.TrimSuffix(dispatchError.Message, "."), a.act))
		return
	case err != nil:
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("the %s write of %s's %s did not land, so nothing was recorded: %v; retry %s", a.status, a.issue, a.act, err, a.act))
		return
	}
	if a.written != nil {
		a.written(ctx, a.issue)
	}
	result, err := s.apply(ctx, "api", requestFactID(a.route), a.fact)
	if err == nil && result.Refusal == nil {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, a.response)
		return
	}
	if err != nil {
		// The cause is logged before the write back's own lines, which follow from it.
		s.log.Error("api: an acceptance's status is written in Dispatch, and its fact could not be applied", "issue", a.issue, "act", a.act, "error", err)
	}
	back := s.writeBack(ctx, a, shown, written)
	if back == "" {
		// The status the write back settled is what Dispatch shows now, so the request's set-back
		// has nothing left to undo. A write back that was not made, or that Dispatch did not
		// settle, leaves it to the outbox.
		s.retireSetBack(ctx, a, pending)
	}
	if err != nil {
		if back != "" {
			// The write back's sentence follows the cause's.
			back = "." + back
		}
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED",
			fmt.Sprintf("the daemon could not record the %s of %s, and the daemon's log names the cause%s; the retry is safe, since the daemon refuses a second %s if it did record this one after all: retry %s",
				a.act, a.issue, back, a.act, a.act))
		return
	}
	s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message+back)
}

// Errors of sendAcceptance: errQueueSetBack, the request's set-back could not be queued before the
// write, so nothing was sent; and errUnsettled, Dispatch answered nothing that settles the request,
// whose set-back stands for the outbox to settle.
var (
	errQueueSetBack = errors.New("the request's set-back could not be queued")
	errUnsettled    = errors.New("Dispatch did not settle the write under its key")
)

// keyedSendAttempts bounds how often one request is sent under its key within the act while
// Dispatch's answers settle nothing (dispatch.Unsettled): a key still in flight, an outage or a lost
// answer. Past it the request's set-back is left to the outbox, which fences the request and writes
// the status before the act back if the request landed (queueSetBack).
const keyedSendAttempts = 3

// sendAcceptance sends a's status over shown in Dispatch, each request under a key of its own and
// with its set-back queued first (queueSetBack), and answers how Dispatch settled it, read as the
// agents' client reads a keyed answer (dispatch.KeyedVerdict):
//
//   - landed: the issue as the write left it, and the set-back's id, which the fact drops once
//     taken, or the route once its write back landed;
//   - refused because the issue changed (ISSUE_CHANGED): the request's set-back is retired, the issue
//     read again, and a request at that read's sequence made under a new key while the read still
//     shows shown's status (an event that kept the status, a message); errStatusMoved where the
//     read shows another status, errChangedUnderEachRead after statusWriteAttempts refusals, and
//     errRereadFailed where that read fails;
//   - refused otherwise: Dispatch's refusal, the request's set-back retired, since no attempt under
//     its key ever lands;
//   - committed (KEY_COMMITTED): the issue's event log after the request's sequence decides, since
//     a close commits its documents' settlement before its status; a status change of the daemon's
//     there is the write landing, and none, or a read of the log or of the issue after it that
//     fails, leaves the request unsettled (errUnsettled, naming which of the three), its set-back
//     standing;
//   - unsettled after keyedSendAttempts sends of the same request under its key: errUnsettled, its
//     set-back left standing for the outbox to settle.
func (s *server) sendAcceptance(ctx context.Context, a acceptAct, shown dispatch.Issue) (dispatch.Issue, int64, dispatch.Issue, error) {
	var pending int64
	written, read, err := s.writeAtRead(ctx, shown, func(ctx context.Context, read dispatch.Issue) (dispatch.Issue, error) {
		write := dispatch.AcceptanceWrite{Key: acceptanceKey(a), Issue: a.issue, Status: a.status, Sequence: read.LastSeq}
		// The request is the daemon's own fenced status write (intake.WriteOwnStatus), so its row
		// holds its reading before anything of it is queued or sent: a write another writer holds
		// that reading for is fenced by writeAtRead, and no event of this request takes another
		// write's asker.
		var written dispatch.Issue
		err := intake.WriteOwnStatus(ctx, s.pool, s.records, intake.OwnWrite{
			Asker:      record.OwnWriteAsker{Issue: a.issue, ReadingSeq: read.LastSeq, Status: a.status, Operation: write.Key},
			DropFailed: s.ownWriteDropFailed,
			Send: func(record.OwnWriteAsker, bool) (bool, error) {
				// Dispatch naming no status, or showing the act's status already, leaves nothing to set back.
				if shown.Status != "" && shown.Status != a.status {
					id, err := s.queueSetBack(ctx, write, shown.Status)
					if err != nil {
						// Nothing of the request was sent, so its row holds the reading for no write.
						return true, fmt.Errorf("%w: %v", errQueueSetBack, err)
					}
					pending = id
				}
				var err error
				written, err = s.sendKeyed(ctx, write)
				switch dispatch.VerdictOf(err) {
				case dispatch.Landed:
					return false, nil
				case dispatch.Unsettled:
					// The cause is kept as text alone: an unechoed refusal is no verdict on the request, so no
					// reader may take its code (ForeignChildrenOpen) for one.
					return false, fmt.Errorf("%w: %v", errUnsettled, err)
				case dispatch.Committed:
					// A status change of the daemon's after the request's sequence is the write landing. With
					// none, the key's request committed something else first (a close's settlement of its
					// documents), and its status may still commit: the set-back stands, for the outbox's fence
					// to settle.
					if written, err = s.committedStatus(ctx, write); err != nil {
						return false, fmt.Errorf("%w: %v", errUnsettled, err)
					}
					return false, nil
				}
				// Dispatch's verdict on this exact request: it never lands, so its row and its set-back go,
				// and an ISSUE_CHANGED has writeAtRead send a new request at a fresh read's sequence.
				s.retireSetBack(ctx, a, pending)
				pending = 0
				var refusal *dispatch.Error
				return !errors.As(err, &refusal) || refusal.Code != dispatch.IdempotencyKeyReused, err
			}})
		if err != nil {
			return dispatch.Issue{}, err
		}
		return written, nil
	})
	return written, pending, read, err
}

// sendKeyed sends write, and again under the same key and bytes while Dispatch's answer settles
// nothing (dispatch.Unsettled), keyedSendAttempts times at most, a beat apart (acceptanceRetryWait),
// and answers the last answer.
func (s *server) sendKeyed(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	var written dispatch.Issue
	var err error
	for attempt := range keyedSendAttempts {
		if attempt > 0 && backoff.Sleep(ctx, s.acceptanceRetryWait) != nil {
			return written, err
		}
		if written, err = s.dispatch.SetAcceptanceStatus(ctx, write); dispatch.VerdictOf(err) != dispatch.Unsettled {
			return written, err
		}
	}
	return written, err
}

// committedStatus says whether write, answered KEY_COMMITTED, landed its status: whether the
// issue's event log after write's sequence holds a status change the daemon made
// (intake.FirstStatusChange), and the issue as Dispatch shows it where it does. It answers an error
// that names why the write is not known to have landed: the log could not be read, it holds no
// status change of the daemon's, or it holds one and the issue could not be read after it.
func (s *server) committedStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	events, err := s.dispatch.EventsAfter(ctx, write.Issue, write.Sequence)
	var change *intake.StatusChange
	if err == nil {
		change, err = intake.FirstStatusChange(events, true)
	}
	if err != nil {
		return dispatch.Issue{}, fmt.Errorf("KEY_COMMITTED, and the issue's event log after the request's sequence could not be read (%v)", err)
	}
	if change == nil {
		return dispatch.Issue{}, errors.New("KEY_COMMITTED, and the log after the request's sequence shows no status change of the daemon's yet")
	}
	issue, err := s.dispatch.IssueRow(ctx, write.Issue)
	if err != nil {
		return dispatch.Issue{}, fmt.Errorf("KEY_COMMITTED, and the log after the request's sequence shows the daemon's status change, but the issue could not be read (%v)", err)
	}
	return issue, nil
}

// acceptanceKey is a fresh Idempotency-Key for one request of a's act (ownWriteKey): the act, the
// issue and a random part, well inside Dispatch's bound (dispatch.IdempotencyKeyMax).
func acceptanceKey(a acceptAct) string {
	return ownWriteKey(a.act, a.issue)
}

// readAndJudge reads the record of issue, nil for none, and asks judge of the act, in one
// read-only transaction of its own. writes is the judgement's word on whether the act writes its
// status ahead of its fact, true where judge is nil.
func (s *server) readAndJudge(ctx context.Context, issue string, judge acceptJudge) (*record.Issue, *intake.Refusal, bool, error) {
	var recorded *record.Issue
	var refusal *intake.Refusal
	writes := true
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if recorded, err = s.records.Issue(ctx, tx, issue); err != nil {
			return err
		}
		if judge != nil {
			refusal, writes, err = judge(ctx, tx)
		}
		return err
	})
	if err != nil {
		return nil, nil, false, err
	}
	return recorded, refusal, writes, nil
}

// queueSetBack queues, before one request of an act is sent, the daemon's set-back of observed,
// the status Dispatch showed before the act, over write.Status, observed at write.Sequence, the
// sequence that request is fenced on (record.ReassertStatusWrite), and answers its id. It is the
// undo of a write the daemon does not record: a daemon that stops between the write and the fact,
// an answer Dispatch did not settle within the act, and a write back that failed each leave it
// standing, for the outbox to run once the act releases the issue's lock. Where Dispatch still
// stands at write.Sequence when it runs, the outbox first posts a fence, after which no request
// fenced on that sequence lands, and judges the read after it (the outbox's fenceUnlanded); it
// writes observed back only where Dispatch shows write.Status and no one but the daemon changed the
// status after write.Sequence (setBackOwed). So it never resends the request, and needs nothing of
// its key. A sign-off that is taken drops it in its fact's transaction (Store.DropSetBacksOver), a
// close that is taken drops every status row (workflow's closeRoot); a refusal of this exact
// request, and a write back that landed, retire it here (retireSetBack). It is a set-back as
// every release decodes one, so a rollback to the release before runs it as its own.
func (s *server) queueSetBack(ctx context.Context, write dispatch.AcceptanceWrite, observed string) (int64, error) {
	var id int64
	err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow(write.Issue, record.ReassertStatusWrite(observed, write.Status, write.Sequence), time.Now().UTC())
		if err != nil {
			return err
		}
		id, err = s.records.EnqueueID(ctx, tx, row)
		return err
	})
	return id, err
}

// retireSetBack deletes the set-back of a's request (queueSetBack), once nothing is left to undo.
// A row it could not delete runs in the outbox, which finds Dispatch at the status the row writes,
// or past the request, and writes nothing over it.
func (s *server) retireSetBack(ctx context.Context, a acceptAct, row int64) {
	if row == 0 {
		return
	}
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.DropOutboxRows(ctx, tx, []int64{row})
	}); err != nil {
		s.log.Warn("could not delete the set-back of a settled request; the outbox runs it, finds Dispatch at its status or past the request, and writes nothing",
			"issue", a.issue, "act", a.act, "row", row, "error", err)
	}
}

// moveNotTaken says whether Dispatch shows the issue (shown) at a status its record has not
// taken: one past the newest event the record applied (LastDispatchSeq) that is neither the status
// that event showed (DispatchStatus) nor the one the daemon holds the issue at (Status), which it
// has queued and Dispatch can show before the write's echo comes back. Such a status is a move the
// consumer has not applied, as the outbox's status row reads one (daemon's statusMoved); an event
// that kept the status, a message, is none. Whose move it is the event log says
// (statusMoverSince): the daemon's own earlier write, a status row whose event is still on its way,
// is no move to refuse over.
func moveNotTaken(recorded record.Issue, shown dispatch.Issue) bool {
	return shown.LastSeq > recorded.LastDispatchSeq && shown.Status != recorded.DispatchStatus && shown.Status != recorded.Status
}

// statusMoverSince is the first event of issue's Dispatch log after seq that changed its status
// and that the daemon did not make (intake.FirstStatusChange), nil for none: a person's or a
// session's move, as the outbox's set-back reads one (daemon's setBackOwed). Only the log names who
// made a change, because the act runs before the consumer can apply the change's event.
func (s *server) statusMoverSince(ctx context.Context, issue string, seq int64) (*intake.StatusChange, error) {
	events, err := s.dispatch.EventsAfter(ctx, issue, seq)
	if err != nil {
		return nil, err
	}
	return intake.FirstStatusChange(events, false)
}

// statusWriteAttempts bounds how often one write of an acceptance's status, or of its write back,
// is refused because the issue changed since the read it was made at (ISSUE_CHANGED) and reads
// the issue again: every event moves the sequence, a message on the issue among them, so a refusal
// usually says only that the read was overtaken, as for the outbox's status row
// (statusWriteReads).
const statusWriteAttempts = 3

// Errors of writeAtRead: errStatusMoved, the issue's status moved off the one its first read
// showed; errChangedUnderEachRead, the issue changed under each of its writes; errRereadFailed,
// the read after a refusal because the issue changed failed; errFenceUnposted, the fence of
// another status write whose row held the write's reading could not be posted; and
// errRereadAfterHeld, the read after such a held reading failed.
var (
	errStatusMoved          = errors.New("the issue's status moved since it was read")
	errChangedUnderEachRead = errors.New("the issue changed under each write")
	errRereadFailed         = errors.New("the issue could not be read again after it changed under the write")
	errFenceUnposted        = errors.New("the fence of the status write that held the reading was not posted")
	errRereadAfterHeld      = errors.New("the issue could not be read again after another status write held its reading")
)

// writeAtRead makes write at the sequence of read, and again at the sequence of a fresh read each
// time Dispatch refuses it because the issue changed (ISSUE_CHANGED), while that fresh read still
// shows read's status: an event that kept the status, a message, leaves the write to make. A write
// that sent nothing because another status write's row holds its reading (an *intake.OwnWriteHeld)
// waits on that write no further: writeAtRead fences the held write (intake.FenceOwnWrite), so that
// it has landed before the fence or never will, and reads again as for ISSUE_CHANGED; a held row
// that names no issue names nothing to fence. It answers the issue as Dispatch answered the write
// and the last read. It answers errStatusMoved, with the read that shows another status, where
// someone moved the issue since, which no write here lands over;
// errChangedUnderEachRead after statusWriteAttempts refusals; errRereadFailed where a fresh read
// after ISSUE_CHANGED fails, and errRereadAfterHeld where one after a held reading fails, the
// read's error kept as text alone, so that no caller takes a code of the read (a 404, a 503) for
// Dispatch's refusal of the write; errFenceUnposted where the held write's fence could not be
// posted, its error kept as text alone for the same reason; and any other error as it came. A
// write whose answer left it unsettled (an *ownWriteUnsettled) is answered as it came whatever its
// code: an ISSUE_CHANGED that settles nothing is no refusal, and the write may have landed.
// sendAcceptance calls it with a write that makes each request under a key of its own, and
// writeBack with its write back.
func (s *server) writeAtRead(ctx context.Context, read dispatch.Issue, write func(context.Context, dispatch.Issue) (dispatch.Issue, error)) (dispatch.Issue, dispatch.Issue, error) {
	from := read.Status
	for range statusWriteAttempts {
		written, err := write(ctx, read)
		var refusal *dispatch.Error
		var held *intake.OwnWriteHeld
		var unsettled *ownWriteUnsettled
		rereadFailed := errRereadFailed
		switch {
		case errors.As(err, &held):
			if err := intake.FenceOwnWrite(ctx, s.dispatch, held.Held); err != nil {
				return dispatch.Issue{}, read, fmt.Errorf("%w: %v", errFenceUnposted, err)
			}
			rereadFailed = errRereadAfterHeld
		case errors.As(err, &unsettled), !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED":
			return written, read, err
		}
		reread, err := s.dispatch.IssueRow(ctx, read.Key)
		if err != nil {
			return dispatch.Issue{}, read, fmt.Errorf("%w: %v", rereadFailed, err)
		}
		if read = reread; read.Status != from {
			return dispatch.Issue{}, read, errStatusMoved
		}
	}
	return dispatch.Issue{}, read, errChangedUnderEachRead
}

// writeBack writes the status Dispatch showed before the act's own write (shown) back in Dispatch
// once the act's fact did not take, and applies that write to the record as the daemon's own
// (recordOwnStatusWrite): the record then stands at the write back's sequence, so the event of the
// act's own write, which is older, changes nothing when the consumer delivers it, where it would
// otherwise take the issue on to the status retro, which the retro and merging both show, or out of
// the workflow at done. It answers a sentence the refusal carries where the write back could not
// be made or recorded, or where Dispatch's answer left it unsettled (an *ownWriteUnsettled), and ""
// otherwise. An unsettled write back may have landed, so its sentence says so and claims no status
// Dispatch shows, and the act's set-back stands for the outbox, as for an acceptance write
// Dispatch did not settle (sendAcceptance's errUnsettled).
//
// It writes back over the act's own write alone, and over nothing that came after it:
//
//   - Nothing, where the record no longer holds the issue in the workflow (record.InWorkflow): the
//     issue was closed since, by that event or by someone, and the done Dispatch shows is right.
//   - Nothing, where the record holds the issue accepted (record.Accepted): another acceptance of
//     the issue recorded since took it to retro, or to merging on the line of the retro beside the
//     merge, whose status, retro, Dispatch shows already. Any other
//     phase the record moved the issue to holds no acceptance, so the act's write is written
//     back: the start of a root a close was judged at admitted on, which the event of the close's
//     own done leaves in the workflow (workflow's closeRootWriteAhead), among them. A move that
//     writes a status of its own, the admission pass's move to awaiting_children among them
//     (workflow's awaitChildren queues PhaseStatus(phase.AwaitingChildren), in_progress, a row that
//     runs after this write back, under the issue's lock), finds Dispatch back at the status it
//     read, or the status repair queues it at its next run (workflow's correctStatuses).
//   - Only at the sequence of a read that shows the act's status (writeAtRead), the first being
//     the act's own write's answer (written), so Dispatch refuses the write back (ISSUE_CHANGED)
//     where anything was recorded on the issue since. A read at another status is someone's later
//     move, a person's close among them, and is left as it is.
//
// Two limits stand at this undo, each documented and neither observed. Each needs a sign_off's or
// a close_root's Dispatch write that its fact then refuses, so that this write back undoes it.
// Both run through the pending-basis seed: an event that is a cue for a step waiting on the
// ancestor's request queues it (workflow's readBasisOnCue), and its read of Dispatch decides
// (workflow's pendingBasisRead, judgeBasisRead):
//
//   - sign_off: while Dispatch showed the ancestor retro, a root's pending registration on the
//     ancestor may end, in this project or another, when a seed reads Dispatch in that window:
//     judgeBasisRead takes the retro Dispatch shows as the ancestor having left R1's first
//     condition, with the person's approval of the version present or not. In this project the
//     seed is queued by another cue in that window, such as the person's approval of the
//     ancestor's document, since the act's own retro event is no cue (workflow's
//     signOffWriteAhead); in another project, by that project's controller tick. The root's
//     architect gets a basis-ended notice naming the ancestor, and registers again once the
//     ancestor is open, which the write back makes it.
//   - close_root: Dispatch's done withdrew the ancestor's open approval requests, and the close
//     of each request is a cue whose seed reads the request closed (workflow's RequestClosed),
//     which ends every root's pending registration on them, here and in other projects. Each
//     root's architect gets a basis-ended notice naming the close, and registers again, or the
//     ancestor's architect requests approval again, once the ancestor is open.
//
// Holding either would need the daemons of two projects to agree on one act, which nothing here
// does: TestARootWhoseWaitARefusedAcceptanceEndedRegistersAgainOnceTheAncestorIsOpen pins the
// recovery.
func (s *server) writeBack(ctx context.Context, a acceptAct, shown, written dispatch.Issue) string {
	recorded, err := s.recordedIssue(ctx, a.issue)
	if err != nil {
		s.log.Error("api: an acceptance's fact did not take, and the record could not be read to write its status back", "issue", a.issue, "act", a.act, "error", err)
		return fmt.Sprintf(" Dispatch shows %s %s, which the daemon does not record, since its record could not be read to write %s back: %v", a.issue, a.status, shown.Status, err)
	}
	if recorded == nil || !record.InWorkflow(*recorded) {
		return ""
	}
	if record.Accepted(*recorded) {
		s.log.Info("api: an acceptance's fact did not take, and the record holds the issue accepted since; its status write stands",
			"issue", a.issue, "act", a.act, "wrote", a.status, "phase", recorded.Phase)
		return ""
	}
	if shown.Status == "" {
		s.log.Error("api: an acceptance's fact did not take, and Dispatch's read before its write named no status to write back", "issue", a.issue, "act", a.act, "wrote", a.status)
		return fmt.Sprintf(" Dispatch shows %s %s, which the daemon does not record, since Dispatch's read before the write named no status to write back", a.issue, a.status)
	}
	read := written
	if read.LastSeq <= 0 {
		if read, err = s.dispatch.IssueRow(ctx, a.issue); err != nil {
			s.log.Error("api: an acceptance's fact did not take, and the issue could not be read to write its status back", "issue", a.issue, "act", a.act,
				"wrote", a.status, "back", shown.Status, "error", err)
			return fmt.Sprintf(" Dispatch shows %s %s, which the daemon does not record, since the issue could not be read to write %s back: %v", a.issue, a.status, shown.Status, err)
		}
	}
	if read.Status != a.status {
		s.log.Info("api: an acceptance's fact did not take, and Dispatch was moved off its status since its write; nothing is written back",
			"issue", a.issue, "act", a.act, "wrote", a.status, "dispatch", read.Status)
		return ""
	}
	// The write back is the architect's act undone (sign_off or close_root), so it names the
	// architect as who asked, as set_child_todo's write does: its row says so before it goes
	// (sendOwnWrite), and its own fact below says so too, so its event names the architect
	// whichever of the two applies first.
	back, now, err := s.writeAtRead(ctx, read, func(ctx context.Context, read dispatch.Issue) (dispatch.Issue, error) {
		return s.sendOwnWrite(ctx, read, record.OwnWriteAsker{Issue: a.issue, ReadingSeq: read.LastSeq, Status: shown.Status,
			Requester: claim.RoleArchitect, Operation: ownWriteKey("write_back", a.issue)})
	})
	var unsettled *ownWriteUnsettled
	switch {
	case errors.Is(err, errStatusMoved):
		s.log.Info("api: an acceptance's fact did not take, and Dispatch was moved off its status since its write; nothing is written back",
			"issue", a.issue, "act", a.act, "wrote", a.status, "dispatch", now.Status)
		return ""
	case errors.As(err, &unsettled):
		s.log.Warn("api: an acceptance's fact did not take, and Dispatch did not settle the write of its status back, which may have landed; the act's set-back stands for the outbox",
			"issue", a.issue, "act", a.act, "wrote", a.status, "back", shown.Status, "error", err)
		return fmt.Sprintf(" Dispatch may still show %s %s, which the daemon does not record: Dispatch did not settle the write of %s back (%v), so it may have landed; the set-back stands, and the outbox writes %s back where Dispatch still shows %s",
			a.issue, a.status, shown.Status, err, shown.Status, a.status)
	case err != nil:
		s.log.Error("api: an acceptance's fact did not take, and the status it wrote in Dispatch could not be written back", "issue", a.issue, "act", a.act,
			"wrote", a.status, "back", shown.Status, "error", err)
		return fmt.Sprintf(" Dispatch shows %s %s, which the daemon does not record, since writing %s back failed: %v", a.issue, a.status, shown.Status, err)
	}
	// The record takes the write back as the architect's, as its row named it.
	if failure := s.recordOwnStatusWrite(ctx, back, claim.RoleArchitect, ""); failure != nil {
		s.log.Warn("api: an acceptance's status was written back in Dispatch, but the record did not take the write; the event of the acceptance's own write may still reach it",
			"issue", a.issue, "act", a.act, "status", shown.Status, "code", failure.code, "reason", failure.message)
	}
	return ""
}

// foreignChildOpenRefusal is the SIGNOFF_CHILD_OPEN refusal of a's act that Dispatch's refusal of
// its status write makes, naming each child that holds it with its project and status, as Dispatch
// named them (dispatch.ForeignChildrenOpen). Dispatch refuses it two ways, and both are one
// refusal here, since each says the same to the daemon: a child holds the act, the write was not
// made, and nothing is recorded or written back. ForeignChildOpen names each open child of another
// project, which holds until it is done or in icebox. ParentStatusConflict, the parent status
// rule (R24) that Dispatch judges first where it is on, names each child that is not done, in any
// project, an iceboxed child of another project included, which holds until it is done. A
// ForeignChildOpen that names no child, each one in a private project Dispatch's credential cannot
// name, still names the act's next step.
func foreignChildOpenRefusal(a acceptAct, children []dispatch.ForeignChild, cause error) string {
	verb, again := "accepted", "Sign off again"
	if a.act == "close_root" {
		verb, again = "closed", "Close the tree again"
	}
	if len(children) == 0 {
		return fmt.Sprintf("Dispatch refused the %s write of %s's %s while a child of another project is open, so nothing was recorded: %v. %s once each open child of another project is done or in icebox",
			a.status, a.issue, a.act, cause, again)
	}
	named := make([]string, len(children))
	for i, child := range children {
		named[i] = fmt.Sprintf("%s (%s, %s)", child.Key, child.Project, child.Status)
	}
	var refusal *dispatch.Error
	if errors.As(cause, &refusal) && refusal.Code == dispatch.ParentStatusConflict {
		return fmt.Sprintf("%s is not %s while these Dispatch children of it are not done: %s. Dispatch's parent status rule refused the %s write, so nothing was recorded. "+
			"A parent is %s after its children; a child of another project is run by that project's daemon, and its own architect or a person moves it. "+
			"%s once each one is done",
			a.issue, verb, strings.Join(named, ", "), a.status, verb, again)
	}
	return fmt.Sprintf("%s is not %s while these Dispatch children of it in other projects are open: %s. Dispatch refused the %s write, so nothing was recorded. "+
		"A parent is %s after its children, a child of another project included; that project's daemon runs the child, and its own architect or a person moves it. "+
		"%s once each one is done or in icebox",
		a.issue, verb, strings.Join(named, ", "), a.status, verb, again)
}

// rootRoute is a route an architect takes only on its tree's root: its refusal code, and its two
// refusals, each a whole message whose one verb is the tree root: forChild when the grant names a
// child of the tree, notOwner when its architect does not own the root. rule follows forChild as
// plain text and is never read as a format. close_root's rule says how a child ends instead
// (record.EndChildRule).
type rootRoute struct{ code, forChild, rule, notOwner string }

var (
	gateRoute = rootRoute{code: "GATE_ROOT_ONLY",
		forChild: "the design gate belongs to the tree root %s; register it there",
		notOwner: "the design gate belongs to the tree root %s; its root architect registers it"}
	closeRootRoute = rootRoute{code: "ROOT_REQUIRED",
		forChild: "close_root ends the tree root %s. ", rule: record.EndChildRule,
		notOwner: "close_root ends the tree root %s; its root architect closes it"}
)

// rootArchitectOf says whether grant acts on recorded, an issue of its tree, as a route that only
// the tree root's own architect takes: recorded is the root, and the grant's architect owns it
// (architectOwns), which for the root only its own architect does. It writes the route's 403
// otherwise.
func (s *server) rootArchitectOf(w http.ResponseWriter, r *http.Request, grant credential.Grant, recorded record.Issue, route rootRoute) bool {
	if !claim.IsTreeRoot(recorded.Key, grant.Tree) {
		s.writeFailure(w, r, http.StatusForbidden, route.code, fmt.Sprintf(route.forChild, grant.Tree)+route.rule)
		return false
	}
	owns, err := s.owns(r.Context(), grant, recorded)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read issue tree membership")
		return false
	}
	if !owns {
		s.writeFailure(w, r, http.StatusForbidden, route.code, fmt.Sprintf(route.notOwner, grant.Tree))
	}
	return owns
}

// architectOwns says whether grant's architect owns recorded, an issue of its tree, for the
// operation op, writing a 403 ISSUE_NOT_OWNED when it does not (owns). The fact the route then
// applies names the architect and the generation read here, and the workflow judges the same rule
// again under the fact lock (workflow's requestRefusal), so this is the early refusal. rerun_child,
// which moves an issue into the workflow and which a sub-architect takes only below its own issue,
// judges its child over the tree's records instead (childOfTree).
func (s *server) architectOwns(w http.ResponseWriter, r *http.Request, grant credential.Grant, recorded record.Issue, op string) bool {
	owns, err := s.owns(r.Context(), grant, recorded)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read issue tree membership")
		return false
	}
	if !owns {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_NOT_OWNED", fmt.Sprintf("%s of %s belongs to its own architect or one above it in the tree, not the architect of %s", op, recorded.Key, grant.Issue))
	}
	return owns
}

// notUnder refuses grant's sub-architect op on key, an issue of its tree that is not under the
// grant's own issue (childOfTree), with architectOwns' status and code (403 ISSUE_NOT_OWNED),
// naming op, in a message of its own.
func (s *server) notUnder(w http.ResponseWriter, r *http.Request, op, key string, grant credential.Grant) {
	s.writeFailure(w, r, http.StatusForbidden, "ISSUE_NOT_OWNED", fmt.Sprintf("%s of %s is refused: the architect of %s takes it only on an issue under %s", op, key, grant.Issue, grant.Issue))
}

// owns says whether grant's architect owns recorded, an issue of its tree: the issue's own
// architect or one above it in its tree (record.ArchitectAbove, the one statement of that rule,
// which the workflow judges again under the fact lock), read in one read-only transaction.
func (s *server) owns(ctx context.Context, grant credential.Grant, recorded record.Issue) (bool, error) {
	if s.pool == nil || s.records == nil {
		return false, errors.New("record dependencies are unavailable")
	}
	var owns bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		owns, err = record.ArchitectAbove(ctx, s.records, tx, grant.Claim, recorded)
		return err
	})
	if err != nil {
		return false, err
	}
	return owns, nil
}

// openStep is the run of the step task of issue stands in at generation, or of the issue's latest
// open run where task is "" (record.Store.OpenStep), read in one read-only transaction: what a
// request about accepting, sign_off and request_backward_move, names on its fact, so the workflow
// refuses it where another run of that run's task stands under the fact lock. Where task is "" and
// runs of two or more tasks are open at generation (record.Store.OpenRuns), the latest of them is
// a guess at the task the request is of, and the fence would hold that task's run rather than the
// run of the task the act moves, so the request is refused 409 TASK_REQUIRED, naming those tasks,
// before any fact. A failed read is answered 500 RECORD_UNAVAILABLE.
func (s *server) openStep(w http.ResponseWriter, r *http.Request, issue string, generation uint64, task string) (record.StepEntry, bool) {
	var entry record.StepEntry
	var tasks []string
	err := func() error {
		if s.pool == nil || s.records == nil {
			return errors.New("record dependencies are unavailable")
		}
		return store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			if task == "" {
				runs, err := s.records.OpenRuns(ctx, tx, []string{issue})
				if err != nil {
					return err
				}
				for _, run := range runs {
					if run.Ref.Generation() == generation {
						tasks = append(tasks, run.Ref.Task().String())
					}
				}
				slices.Sort(tasks)
				if tasks = slices.Compact(tasks); len(tasks) > 1 {
					return nil
				}
			}
			var err error
			entry, err = s.records.OpenStep(ctx, tx, issue, generation, task)
			return err
		})
	}()
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the step the issue stands in")
		return record.StepEntry{}, false
	}
	if len(tasks) > 1 {
		s.writeFailure(w, r, http.StatusConflict, "TASK_REQUIRED", fmt.Sprintf("tasks %s of %s each run a step: name the task with task.",
			strings.Join(tasks, ", "), issue))
		return record.StepEntry{}, false
	}
	return entry, true
}

// removedChildRoute answers an older plugin's call of a child route that this daemon no longer
// serves, park_child's. It reads no body, applies no fact and writes nothing to Dispatch, and
// answers 410 ROUTE_REMOVED with the rule that replaced it (record.EndChildRule). An older plugin's
// tool gives its agent the code and the reason of any 4xx as the result of the call; a 502 or a
// 503 would be retried, and STALE_PLUGIN_CONTRACT would end the plugin.
func (s *server) removedChildRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed. "+record.EndChildRule)
}

// removedReleaseRoute answers an older plugin's call of release_children's route as
// removedChildRoute answers park_child's, naming the operation that replaced it.
func (s *server) removedReleaseRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed. Set each child todo with set_child_todo, one call per child "+
		"(POST /legion/v1/children/todo with grantId and issue), which a plugin at this daemon's contract offers; "+
		"its answer says whether the child runs a phase and, when it does not, why it cannot start.")
}

// rerunChild runs a child the architect owns (childOfTree: for a sub-architect, an issue under its
// own) again once it is out of the workflow, by moving it to todo in Dispatch, the move a human
// would make, and applies that move to the record before it answers (applyOwnStatusWrite), as the
// move's event would; the event, once delivered, changes nothing. The child is at done, so the
// todo is a request for new work, which the record decides (the workflow's RouteRequest, at its
// requestDoor). Where the record holds the child's merge, with its base and its final head, one
// next change of the child starts in its tree at admitted (StartRequestedChange), and its first
// step takes no plan of an earlier generation: it takes the plan its owner gives the change, or the
// project's default steps. Where the record holds no proof of the merge and a person confirmed
// that the work never merged, or the child was parked and never closed, the child's next run
// enters its tree at admitted (the workflow's ReenterChild), and its slot starts the first step of
// its plan, the newest plan its owner gave or the project's default steps. Every other request, a
// known merge that lacks its base or its final head among them, waits for the child's merge read,
// and nothing starts until that read answers. A child still in the workflow is refused
// (childRunning), and so is a child under a closed ancestor, the tree's root among them
// (childstep.UnderClosedParent, PARENT_CLOSED), judged over the tree's records childOfTree read. A
// tree whose root left the workflow without closing, parked at backlog, icebox or triage, runs
// nothing more: a todo that reached its child anyway admits nothing (treerule.ObserveChild), so the
// rerun is refused TREE_LEFT_WORKFLOW.
//
// Only after those judgements does it read the child from Dispatch, through the request's cached
// reader, which reads a child whose detail read fails from the project listing. A reading whose
// status is not the Dispatch status the record holds (record.Issue.DispatchStatus) is a move the
// daemon has not taken yet, a person's icebox among them: the rerun answers 409 ISSUE_CHANGED
// naming both statuses and writes nothing (rerunUntaken). Otherwise it writes todo at the sequence
// of that reading (setDispatchStatus), not at the record's: a comment or a role-holder change on
// the child moves its sequence with no status event the record would take. A change Dispatch
// recorded after the reading refuses the write 409 ISSUE_CHANGED, and the record takes nothing
// from it.
func (s *server) rerunChild(w http.ResponseWriter, r *http.Request) {
	tree, ok := s.childOfTree(w, r)
	if !ok {
		return
	}
	child := tree.issue
	if child.Phase != phase.Done {
		s.writeFailure(w, r, http.StatusConflict, "CHILD_RUNNING", childRunning(child))
		return
	}
	if refusal := childstep.UnderClosedParent(stepMembers(tree.members), child.Key, rerunChildRoute.name); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	at := slices.IndexFunc(tree.members, func(member record.Issue) bool { return member.Key == child.Tree })
	if at < 0 {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the tree root")
		return
	}
	if root := tree.members[at]; root.Left() {
		s.writeFailure(w, r, http.StatusConflict, "TREE_LEFT_WORKFLOW", fmt.Sprintf("the tree %s left the workflow, so %s cannot run in it again", root.Key, child.Key))
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	read := s.cachedIssueReader(rerunChildRoute.name)
	reading, ok := read(w, r, child.Key)
	if !ok {
		return
	}
	if (reading.Parent == nil) != (child.Parent == nil) || reading.Parent != nil && *reading.Parent != *child.Parent {
		s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", fmt.Sprintf("%s's parent changed in Dispatch; nothing was written. Read it again after the daemon has taken the move.", child.Key))
		return
	}
	below, ok := s.treeChain(w, r, child.Key, reading, tree.grant.Tree, read)
	if !ok {
		return
	}
	if tree.grant.Issue != tree.grant.Tree && !slices.Contains(below, tree.grant.Issue) {
		s.notUnder(w, r, rerunChildRoute.name, child.Key, tree.grant)
		return
	}
	if reading.Status != child.DispatchStatus {
		s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", rerunUntaken(child, reading))
		return
	}
	if written, ok := s.setDispatchStatus(w, r, rerunChildRoute, callerOf(tree.grant), reading, "todo", claim.RoleArchitect, ""); ok && s.applyOwnStatusWrite(w, r, written, claim.RoleArchitect, "") {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
	}
}

// rerunUntaken is rerun_child's 409 ISSUE_CHANGED for a child whose reading in the request shows
// another status than the Dispatch status its record took: a move the daemon has not taken yet,
// which a rerun would write over. It stands while Dispatch's status and the record's differ: it
// clears once the record takes the move from its Dispatch event, or once Dispatch shows the
// record's status again. read_record withholds the record's Dispatch status, so the text names
// what the architect can read, the child in Dispatch, and when the same call is refused.
func rerunUntaken(child record.Issue, reading dispatch.Issue) string {
	return fmt.Sprintf("Dispatch shows %[1]s %[2]s, but the daemon's record took %[3]s: a move that the daemon has not taken yet. Nothing was written. "+
		"The daemon takes that move from its Dispatch event. Read %[1]s in Dispatch (dispatch read --issue %[1]s), decide on what it shows, "+
		"and call rerun_child again once the daemon has taken that move; the same call is refused this way while Dispatch's status and the daemon's record differ.",
		child.Key, reading.Status, child.DispatchStatus)
}

// childRunning is why rerun_child refuses child, which the record holds in the workflow
// (CHILD_RUNNING), told as what the architect does next: an architect writes no status on a child
// (record.EndChildRule), so only the controller or a person takes a running child out of the
// workflow, and the rerun follows once read_record shows it at done.
func childRunning(child record.Issue) string {
	return fmt.Sprintf("%[1]s is in phase %[2]s, so rerun_child cannot run it again now: rerun_child takes a child out of the workflow at done. "+
		"To stop or restart a running child, ask the controller (escalate) or a person. Call rerun_child again when read_record shows %[1]s at phase done.",
		child.Key, child.Phase)
}

// treeChild is rerun_child's child as childOfTree authorized it: its record, every record of its
// tree read with it, and the architect's grant.
type treeChild struct {
	issue   record.Issue
	members []record.Issue
	grant   credential.Grant
}

// childOfTree reads rerun_child's ChildRequest and authorizes it: an architect's grant, and an
// issue of its tree that the architect owns for the rerun (record.OwnsUnder) other than the tree
// root, which leaves the workflow only with the whole tree. A sub-architect owns only the issues
// under its own issue, never its own issue, the root, a sibling or an issue under a sibling: an
// issue's run is moved by an architect above it, as set_child_todo holds one to its Dispatch chain
// (childstep.Todo).
//
// It reads the issue and its tree once (ownedIssueInTree), judges the architect's place in the tree
// and its ownership over those records, then answers them, so rerunChild makes every judgement of
// the request over that one read. Before that read, and after the architect's grant, it takes the
// project step (issueOfOwnProject): an issue of another Dispatch project is refused 403
// ISSUE_OF_ANOTHER_PROJECT, so the record of a foreign child, where the record holds one, is never
// read and never moved. Ownership is judged first among the record's judgements, so a
// sub-architect that names an issue not under its own is told only that, whatever the issue's run.
// The tree root's architect owns every issue of its tree, so it gets each of the route's answers,
// CHILD_REQUIRED for the root included. It answers the architect's grant beside the child, since
// the rerun's status write names the claim it was minted for (callerOf).
func (s *server) childOfTree(w http.ResponseWriter, r *http.Request) (treeChild, bool) {
	var req ChildRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return treeChild{}, false
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return treeChild{}, false
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return treeChild{}, false
	}
	if !s.issueOfOwnProject(w, r, req.Issue) {
		return treeChild{}, false
	}
	recorded, members, owned, err := s.ownedIssueInTree(r.Context(), req.Issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) {
		return treeChild{}, false
	}
	child := *recorded
	if !record.OwnsUnder(members, child.Tree, grant.Issue, child) {
		s.notUnder(w, r, "rerun_child", child.Key, grant)
		return treeChild{}, false
	}
	if claim.IsTreeRoot(child.Key, child.Tree) {
		s.writeFailure(w, r, http.StatusForbidden, "CHILD_REQUIRED", fmt.Sprintf("%s is the tree root. rerun_child takes a child of it.", child.Key))
		return treeChild{}, false
	}
	return treeChild{issue: child, members: members, grant: grant}, true
}

func validPhase(value phase.Phase) bool {
	return slices.Contains(phase.All, value)
}

func validUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index, character := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if character != '-' {
				return false
			}
			continue
		}
		if !((character >= '0' && character <= '9') || (character >= 'a' && character <= 'f') ||
			(character >= 'A' && character <= 'F')) {
			return false
		}
	}
	return true
}
