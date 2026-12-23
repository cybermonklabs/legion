package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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

// WaveReleaseRequest asks an architect to move selected children in its tree to todo.
type WaveReleaseRequest struct {
	GrantID string   `json:"grantId"`
	Issues  []string `json:"issues"`
}

// WaveReleaseResponse answers release_children. A release is accepted whatever the children's
// links say, so released is every issue the request named, each once, in the order the request
// first named it: no child of a wave is lost, and the architect is never asked to send the request
// again. started and held then say what the release did with each of them: started compares each
// child's record read before the request's writes with its record read after them
// (startedByRelease), and held is judged from the blockers Dispatch showed the request, against
// the mirror (blockers.UnfinishedOf) — the same list the child's own todo event carries — not from
// the child's record.
//
// started names children whose first phase began since the request's first read. held names
// children that did not start because they wait on unfinished issues, and names those issues.
// A child withheld by a closed design gate is in released alone until the gate opens.
// If a child joins a line the last rank decision does not cover, the daemon reads the next
// decision outside the request's transaction. The pass that applies it can start the child
// when a slot is free. The response lists the child in started only if that start commits
// before the request reads the child again. Otherwise the child is in released alone.
// The lists follow the request's order.
type WaveReleaseResponse struct {
	Released []string    `json:"released"`
	Started  []string    `json:"started"`
	Held     []HeldChild `json:"held"`
}

// MarshalJSON keeps `released`, `started` and `held` arrays on the wire, empty rather than `null`:
// the plugin's parse of this answer refuses a null where it reads an array.
func (wr WaveReleaseResponse) MarshalJSON() ([]byte, error) {
	type wire WaveReleaseResponse
	out := wire(wr)
	if out.Released == nil {
		out.Released = []string{}
	}
	if out.Started == nil {
		out.Started = []string{}
	}
	if out.Held == nil {
		out.Held = []HeldChild{}
	}
	return json.Marshal(out)
}

// HeldChild is one released child the daemon did not start, and the issues it waits on that are
// not done — the keys of its Dispatch blocked-by links, including any the daemon has not yet
// observed as an issue of its own. It is record.BlockedIssue, the row the state's `blocked` and
// a tick controller notice carry: one issue and what it waits on, declared once below all three
// and validated by the one schema the plugin reads them all through. Its own MarshalJSON is what
// keeps `blockedBy` an array here too, empty rather than `null`. A held child never carries the
// row's `cycle` (record.BlockedIssue.Cycle): releaseOutcome builds it from the child's blocked_by
// links alone, and the children-first judgement that names a cycle is the state's and the tick's.
type HeldChild = record.BlockedIssue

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

// ChildRequest names the child of the architect's tree that rerun_child runs again.
type ChildRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
}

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

func isPhaseWorker(role claim.Role) bool {
	return claim.IsRole(role) && role != claim.RoleArchitect
}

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

func (s *server) ownedIssue(ctx context.Context, issue string, architect claim.Token) (recorded *record.Issue, owned bool, err error) {
	recorded, _, owned, err = s.readOwnedIssue(ctx, issue, architect, false)
	return recorded, owned, err
}

func (s *server) ownedIssueInTree(ctx context.Context, issue string, architect claim.Token) (recorded *record.Issue, members []record.Issue, owned bool, err error) {
	return s.readOwnedIssue(ctx, issue, architect, true)
}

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

func (s *server) architectForIssue(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, record.Issue, bool) {
	grant, recorded, ok := s.architectOfRecord(w, r, grantID, issue)
	if !ok || s.notRecorded(w, r, recorded) {
		return credential.Grant{}, record.Issue{}, false
	}
	return grant, *recorded, true
}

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

func (s *server) notRecorded(w http.ResponseWriter, r *http.Request, recorded *record.Issue) bool {
	if recorded == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return true
	}
	return false
}

func requestFactID(route string) string {
	return "api:" + route + ":" + rand.Text()
}

func (s *server) applyFact(w http.ResponseWriter, r *http.Request, eventID string, fact intake.Fact, response any) {
	if s.factTaken(w, r, eventID, fact) {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, response)
	}
}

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
	if !ok || !s.rootArchitectOf(w, r, grant, recorded, gateRoute) {
		return
	}
	step, ok := s.registeredStep(w, r, req.Step)
	if !ok {
		return
	}
	root, ok := s.gateIssue(w, r, req.Issue)
	if !ok {
		return
	}
	since, readAt := root.LastSeq, time.Now().UTC()
	approval, ok := s.documentOfIssue(w, r, artifactID, req.Issue, "register_gate")
	if !ok {
		return
	}
	if len(s.steps) > 0 && !stepDocument(step, approval) {
		s.writeFailure(w, r, http.StatusConflict, "GATE_STEP_DOCUMENT_MISMATCH", fmt.Sprintf(
			"%s is not the %s step's document of %s; that step records the issue's %s", artifactID, step, req.Issue, step.Document()))
		return
	}
	if req.Version > approval.LatestVersion {
		s.writeFailure(w, r, http.StatusConflict, "VERSION_NOT_IN_DISPATCH", fmt.Sprintf(
			"Dispatch shows %s at version %d, not %d; register the version you requested approval of", artifactID, approval.LatestVersion, req.Version))
		return
	}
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
	reviews := sync.OnceValues(func() ([]dispatch.Review, error) {
		list, err := s.dispatch.Reviews(r.Context(), artifactID)
		if err != nil {
			return nil, &readFailure{what: "the reviews of " + artifactID, err: err}
		}
		if len(list) > 0 {
			intake.LogRefusedReview(s.log, root.Key, artifactID, list[0], "read", "reviews")
		}
		return list, nil
	})
	if len(s.steps) > 0 && approval.DigestOwed == nil {
		var err error
		if fact.OlderApproval, fact.OlderChanges, err = olderReview(approval, reviews); err != nil {
			s.refuseFailedRead(w, r, err)
			return
		}
	}
	if req.basisNamed() {
		if fact.Basis, ok = s.registrationBasis(w, r, grant, req, step, root, artifactID, approval, reviews); !ok {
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

func olderReview(approval dispatch.Approval, reviews func() ([]dispatch.Review, error)) (*record.PersonApproval, *record.EventMark, error) {
	if approval.Version == nil || *approval.Version >= approval.LatestVersion || !approval.ByPerson() {
		return nil, nil, nil
	}
	version, mark := *approval.Version, record.EventMark{Seq: approval.Seq, At: approval.At}
	state := approval.State
	if state == "awaiting" {
		list, err := reviews()
		if err != nil {
			return nil, nil, err
		}
		state = ""
		if len(list) > 0 && list[0].Version == version && list[0].ByPerson() {
			state = list[0].State
		}
	}
	switch state {
	case "stale", "approved":
		return &record.PersonApproval{Version: version, Mark: mark}, nil, nil
	case "changes_requested":
		return nil, &mark, nil
	}
	return nil, nil, nil
}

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

func stepNames(steps []record.DesignStep) string {
	return strings.Join(record.StepNames(steps), ", ")
}

func stepDocument(step record.DesignStep, document dispatch.Approval) bool {
	return stepRecords(step, document.Primary, document.Role)
}

func stepRecords(step record.DesignStep, primary bool, role string) bool {
	switch step {
	case record.DesignStepSpec:
		return primary
	case record.DesignStepCriteria:
		return role == dispatch.ArtifactRoleVerification
	}
	return false
}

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

func (s *server) releasableChild(w http.ResponseWriter, r *http.Request, grant credential.Grant, key string, read issueReader) (child dispatch.Issue, write bool, ok bool) {
	child, found := read(w, r, key)
	if !found {
		return dispatch.Issue{}, false, false
	}
	inTree := func() (throughGrant, ok bool) {
		below, ok := s.treeChain(w, r, key, child, grant.Tree, read)
		return slices.Contains(below, grant.Issue), ok
	}
	byRoot := claim.IsTreeRoot(grant.Issue, grant.Tree)
	if !byRoot {
		under := false
		if key != grant.Tree {
			if under, ok = inTree(); !ok {
				return dispatch.Issue{}, false, false
			}
		}
		if !under {
			s.notUnder(w, r, "release_children", key, grant)
			return dispatch.Issue{}, false, false
		}
	}
	write = true
	switch child.Status {
	case "triage", "backlog", "icebox":
	case "todo":
		write = false
	default:
		stopped := false
		if child.Status != record.DoneStatus {
			var err error
			if stopped, err = s.stoppedRun(r.Context(), key, grant.Tree); err != nil {
				s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read the record of %s", key))
				return dispatch.Issue{}, false, false
			}
		}
		if !stopped {
			s.writeFailure(w, r, http.StatusConflict, "ISSUE_ALREADY_RELEASED", fmt.Sprintf("%s is %s; release_children releases only a triage, backlog, or icebox child", key, child.Status))
			return dispatch.Issue{}, false, false
		}
	}
	if byRoot {
		if _, ok = inTree(); !ok {
			return dispatch.Issue{}, false, false
		}
	}
	return child, write, true
}

func (s *server) stoppedRun(ctx context.Context, key, tree string) (bool, error) {
	if s.pool == nil || s.records == nil {
		return false, errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read whether the run of "+key+" stopped",
		func(ctx context.Context, tx pgx.Tx) (bool, error) {
			recorded, err := s.records.Issue(ctx, tx, key)
			if err != nil || recorded == nil || claim.IsTreeRoot(recorded.Key, recorded.Tree) {
				return false, err
			}
			if recorded.Tree == tree {
				return recorded.Phase == phase.Done, nil
			}
			root, err := s.records.Issue(ctx, tx, recorded.Tree)
			if err != nil || root == nil {
				return false, err
			}
			return record.ParkedPastLinger(*root, s.now()), nil
		})
}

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

const (
	maxChildReleaseAttempts = 3
	childReleaseBackoff     = time.Second
)

func (s *server) enterTodoChild(w http.ResponseWriter, r *http.Request, grant credential.Grant, child dispatch.Issue, read issueReader, todoNow func(string) bool) (string, bool) {
	recorded, err := s.recordedIssue(r.Context(), child.Key)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read the record of %s", child.Key))
		return "", false
	}
	if recorded != nil && recorded.Tree != grant.Tree {
		refusal := intake.ChildInOtherTree(child.Key, recorded.Tree, grant.Tree)
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return "", false
	}
	if recorded != nil {
		return "", s.clearChildReleaseRetry(w, r, child.Key)
	}
	observed := intake.ObservedIssue(child)
	if s.prepare != nil {
		prepared, err := s.prepare(r.Context(), observed)
		var later *intake.RetryLater
		switch {
		case errors.As(err, &later):
			s.writeFailure(w, r, http.StatusConflict, "CHILD_RELEASE_BACKOFF", fmt.Sprintf("%s: %v; retry after %s", child.Key, err, later.After))
			return "", false
		case err != nil:
			s.writeFailure(w, r, http.StatusBadGateway, "REPOSITORY_READ_FAILED", fmt.Sprintf("could not read the repository of %s: %v; retry release_children", child.Key, err))
			return "", false
		}
		observed = prepared
	}
	if _, err := s.apply(r.Context(), "api", requestFactID("waves/release"), observed); err != nil {
		s.logRequestFailure(r, err, "api: record a released child", "issue", child.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf("could not record %s", child.Key))
		return "", false
	}
	if recorded, err = s.recordedIssue(r.Context(), child.Key); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read the record of %s", child.Key))
		return "", false
	}
	if recorded != nil {
		return "", s.clearChildReleaseRetry(w, r, child.Key)
	}
	parent := observed.Parent
	if s.unread != nil {
		repo, ok, handled := s.enterOnUnreadRepository(w, r, grant, child, observed.ResolvedRepo, read, todoNow)
		if handled {
			return repo, ok
		}
	}
	return "", s.scheduleChildReleaseRetry(w, r, grant, child, parent)
}

func (s *server) enterOnUnreadRepository(w http.ResponseWriter, r *http.Request, grant credential.Grant, child dispatch.Issue, resolved string, read issueReader, todoNow func(string) bool) (repo string, ok, handled bool) {
	if s.unread(resolved) {
		repo = resolved
	}
	var chain []dispatch.Issue
	seen := map[string]bool{child.Key: true}
	for key := intake.ObservedIssue(child).Parent; key != "" && !seen[key]; {
		seen[key] = true
		above, err := s.recordedIssue(r.Context(), key)
		if err != nil {
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read the record of %s", key))
			return "", false, true
		}
		if above != nil {
			break
		}
		issue, read := read(w, r, key)
		if !read {
			return "", false, true
		}
		chain = append(chain, issue)
		if repo == "" && issue.ResolvedRepo != "" && s.unread(issue.ResolvedRepo) {
			repo = issue.ResolvedRepo
		}
		key = intake.ObservedIssue(issue).Parent
	}
	if repo == "" {
		return "", false, false
	}
	parent := intake.ObservedIssue(child).Parent
	var stop *dispatch.Issue
	for i := range chain {
		if chain[i].Status != "todo" && !todoNow(chain[i].Key) {
			stop = &chain[i]
			break
		}
	}
	if stop == nil {
		if !s.clearChildReleaseRetry(w, r, child.Key) {
			return "", false, true
		}
		ok := s.tellReleaseWait(w, r, grant, child, parent, repo, "")
		if ok {
			s.log.Info("api: release_children's todo child waits for GitHub to answer its repository's installation or default-branch read; the daemon records it then",
				"issue", child.Key, "tree", grant.Tree, "repo", repo)
		}
		return repo, ok, true
	}
	blocker := *stop
	if !s.clearChildReleaseRetry(w, r, child.Key) {
		return "", false, true
	}
	return repo, s.tellReleaseWait(w, r, grant, child, parent, repo, fmt.Sprintf(
		"%s is todo but not recorded: the daemon records a child only under a recorded parent, and %s, on its parent chain, is %s and not recorded, so the recovery of %s (left out for now because GitHub did not answer its App installation read, or its default-branch read past GitHub's rate limit) will not record %s either. Release %s first, then release %s again.",
		child.Key, blocker.Key, blocker.Status, repo, child.Key, blocker.Key, child.Key)), true
}

func (s *server) tellReleaseWait(w http.ResponseWriter, r *http.Request, grant credential.Grant, child dispatch.Issue, parent, repo, reason string) bool {
	if s.await != nil && !s.await(repo, grant.Tree, child.Key, parent) {
		s.log.Info("api: release_children's child was on a repository the daemon no longer holds unread, so its release is retried rather than left to a recovery",
			"issue", child.Key, "tree", grant.Tree, "repo", repo)
		return s.scheduleChildReleaseRetry(w, r, grant, child, parent)
	}
	if reason == "" {
		return true
	}
	if err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow(grant.Issue, record.Notice{Kind: "child-release-stalled", Role: claim.RoleArchitect, Reason: reason}, time.Now().UTC())
		if err != nil {
			return err
		}
		return s.records.Enqueue(ctx, tx, row)
	}); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "NOTICE_UNAVAILABLE", fmt.Sprintf("could not tell the architect that %s waits", child.Key))
		return false
	}
	return true
}

func pendingAncestor(child dispatch.Issue, byKey map[string]releasedChild, pending map[string]string) (string, string) {
	seen := map[string]bool{child.Key: true}
	for parent := child.Parent; parent != nil && !seen[*parent]; {
		if repo, waits := pending[*parent]; waits {
			return *parent, repo
		}
		above, inWave := byKey[*parent]
		if !inWave {
			return "", ""
		}
		seen[*parent] = true
		parent = above.view.Parent
	}
	return "", ""
}

func (s *server) clearChildReleaseRetry(w http.ResponseWriter, r *http.Request, issue string) bool {
	if err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.DeleteReleaseRetry(ctx, tx, issue)
	}); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not clear the release retry of %s", issue))
		return false
	}
	return true
}

func (s *server) scheduleChildReleaseRetry(w http.ResponseWriter, r *http.Request, grant credential.Grant, child dispatch.Issue, parent string) bool {
	now := time.Now().UTC()
	var retry record.ReleaseRetry
	var exhausted, told, backoff bool
	if err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := s.records.ReleaseRetry(ctx, tx, child.Key)
		if err != nil {
			return err
		}
		switch {
		case current != nil && current.Sequence == child.LastSeq && current.Exhausted:
			retry, exhausted = *current, true
			return nil
		case current != nil && current.Sequence == child.LastSeq && now.Before(current.NextAt):
			retry, backoff = *current, true
			return nil
		case current != nil && current.Sequence == child.LastSeq:
			retry = *current
			retry.Attempts++
		default:
			retry = record.ReleaseRetry{Issue: child.Key, Sequence: child.LastSeq, Attempts: 1}
		}
		retry.NextAt = now.Add(childReleaseBackoff << (retry.Attempts - 1))
		retry.Exhausted = retry.Attempts >= maxChildReleaseAttempts
		if retry.Exhausted {
			row, err := record.NewOutboxRow(grant.Issue, record.Notice{Kind: "child-release-stalled", Role: claim.RoleArchitect,
				Reason: fmt.Sprintf("%s is todo but its parent %s has not reached the daemon after %d releases; inspect the tree before trying again", child.Key, parent, retry.Attempts)}, now)
			if err != nil {
				return err
			}
			if err := s.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
			exhausted, told = true, true
		}
		return s.records.PutReleaseRetry(ctx, tx, retry)
	}); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RETRY_UNAVAILABLE", fmt.Sprintf("could not record the release retry of %s", child.Key))
		return false
	}
	if exhausted {
		notified := "a child-release-stalled notice was queued when the attempts ran out"
		if told {
			notified = fmt.Sprintf("the architect of %s was notified", grant.Issue)
		}
		s.writeFailure(w, r, http.StatusConflict, "CHILD_RELEASE_STALLED", fmt.Sprintf("%s is todo but its parent %s has not reached the daemon after %d attempts; %s", child.Key, parent, retry.Attempts, notified))
		return false
	}
	if backoff {
		s.writeFailure(w, r, http.StatusConflict, "CHILD_RELEASE_BACKOFF", fmt.Sprintf("%s is waiting for %s's release; retry after %s", child.Key, parent, time.Until(retry.NextAt).Round(time.Millisecond)))
		return false
	}
	s.writeFailure(w, r, http.StatusConflict, "CHILD_NOT_RECORDED", fmt.Sprintf("%s is todo but not recorded: the daemon records a child only under a recorded parent (%s) of a live tree; retry after %s", child.Key, parent, childReleaseBackoff<<(retry.Attempts-1)))
	return false
}

type issueReader func(w http.ResponseWriter, r *http.Request, key string) (dispatch.Issue, bool)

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

const releaseChildrenRoute = "release_children"

func (s *server) waveRelease(w http.ResponseWriter, r *http.Request) {
	var req WaveReleaseRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}) {
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	if req.Issues == nil {
		req.Issues = []string{}
	}
	named := make(map[string]bool, len(req.Issues))
	req.Issues = slices.DeleteFunc(req.Issues, func(key string) bool {
		twice := named[key]
		named[key] = true
		return twice
	})
	for _, issue := range req.Issues {
		if !s.issueOfOwnProject(w, r, issue) {
			return
		}
	}
	read := s.cachedIssueReader(releaseChildrenRoute)
	children := make([]releasedChild, 0, len(req.Issues))
	for _, issue := range req.Issues {
		child, write, ok := s.releasableChild(w, r, grant, issue, read)
		if !ok {
			return
		}
		children = append(children, releasedChild{view: child, write: write})
	}
	if err := s.readReleasedBefore(r.Context(), children); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the records of the children to release")
		return
	}
	if !s.adoptReleasedChildren(w, r, grant.Tree, children) {
		return
	}
	ordered := releaseOrder(children)
	underTodo := underTodoChild(children)
	written := make(map[string]dispatch.Issue, len(ordered))
	var wrote []string
	route := statusWriteRoute{
		name:    releaseChildrenRoute,
		changed: func(reading dispatch.Issue) string { return releaseChanged(reading, wrote) },
		held: func(reading dispatch.Issue) string {
			return releaseRefused(reading, wrote, heldStatusWriteRefusal(reading))
		},
		unsettled: func(reading dispatch.Issue, why string) string { return releaseUnsettled(reading, wrote, why) },
	}
	caller := callerOf(grant)
	write := func(child releasedChild) bool {
		issue, ok := s.setDispatchStatus(w, r, route, caller, child.view, "todo", claim.RoleArchitect, "")
		if ok {
			written[child.view.Key] = issue
			wrote = append(wrote, child.view.Key)
		}
		return ok
	}
	record := func(child releasedChild) {
		if failure := s.recordOwnStatusWrite(r.Context(), written[child.view.Key], claim.RoleArchitect, ""); failure != nil {
			s.log.Warn("api: release_children wrote a child todo, but the record did not take the write; the write's event will record it",
				"issue", child.view.Key, "code", failure.code, "reason", failure.message)
		}
	}
	for _, child := range ordered {
		if child.write && !underTodo[child.view.Key] && !write(child) {
			return
		}
	}
	for _, child := range ordered {
		if child.write && !underTodo[child.view.Key] {
			record(child)
		}
	}
	byKey := make(map[string]releasedChild, len(children))
	for _, child := range children {
		byKey[child.view.Key] = child
	}
	todoNow := func(key string) bool {
		if _, done := written[key]; done {
			return true
		}
		child, inWave := byKey[key]
		return inWave && !child.write
	}
	pending := map[string]string{}
	for _, child := range ordered {
		switch {
		case !child.write:
			repo, ok := s.enterTodoChild(w, r, grant, child.view, read, todoNow)
			if !ok {
				return
			}
			if repo != "" {
				pending[child.view.Key] = repo
			}
		case underTodo[child.view.Key]:
			if above, repo := pendingAncestor(child.view, byKey, pending); above != "" {
				pending[child.view.Key] = repo
				parent := intake.ObservedIssue(child.view).Parent
				if !s.tellReleaseWait(w, r, grant, child.view, parent, repo, fmt.Sprintf(
					"%s was not written todo: it is under %s, which is not recorded, and the daemon records a child only under a recorded parent; %s is left out for now because GitHub did not answer its App installation read, or its default-branch read past GitHub's rate limit. Release %s again once %s is recorded. If %s is still not recorded when the daemon recovers %s, the daemon tells the architect that owns %s, or the tree root's architect if %s is not recorded in this tree then.",
					child.view.Key, above, repo, child.view.Key, above, child.view.Key, repo, parent, parent)) {
					return
				}
				continue
			}
			if !write(child) {
				return
			}
			record(child)
		}
	}
	started, held, err := s.releaseOutcome(r.Context(), children)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read what the released children wait on")
		return
	}
	s.writeAnswer(w, r, AnswerWaveRelease, http.StatusOK, WaveReleaseResponse{Released: req.Issues, Started: started, Held: held})
}

func releaseChanged(reading dispatch.Issue, wrote []string) string {
	return releaseRefused(reading, wrote, fmt.Sprintf(
		"%[1]s changed in Dispatch after this release read it at sequence %[2]d, so %[1]s was not written todo, and the record takes nothing from that write.",
		reading.Key, reading.LastSeq))
}

func releaseRefused(reading dispatch.Issue, wrote []string, why string) string {
	return fmt.Sprintf("%[1]s %[2]s Read %[3]s again (dispatch read --issue %[3]s), decide again, and call release_children again with the same wave.",
		why, releaseAccount(wrote, "the refused write"), reading.Key)
}

func releaseUnsettled(reading dispatch.Issue, wrote []string, why string) string {
	return fmt.Sprintf("%[1]s %[2]s Read %[3]s again (dispatch read --issue %[3]s) before you decide again; release_children of the same wave at the same reading sends the same write again under its key.",
		why, releaseAccount(wrote, "that write"), reading.Key)
}

func releaseAccount(wrote []string, write string) string {
	before := "This request wrote no child todo before it."
	if len(wrote) > 0 {
		before = fmt.Sprintf("This request wrote %s todo before it: those writes stand, and the daemon records each of those children, at the latest from its write's event.",
			strings.Join(wrote, ", "))
	}
	return before + " What else this request did before " + write +
		" stands too: a child it adopted into the tree, and the record of a child that was already todo."
}

type releasedChild struct {
	view   dispatch.Issue
	write  bool
	before *record.Issue
}

func (s *server) readReleasedBefore(ctx context.Context, children []releasedChild) error {
	if s.pool == nil {
		return errors.New("record dependencies are unavailable")
	}
	return store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		for i := range children {
			var err error
			if children[i].before, err = s.records.Issue(ctx, tx, children[i].view.Key); err != nil {
				return err
			}
		}
		return nil
	})
}

func releaseOrder(children []releasedChild) []releasedChild {
	byKey := make(map[string]releasedChild, len(children))
	for _, child := range children {
		byKey[child.view.Key] = child
	}
	depth := make(map[string]int, len(children))
	for _, child := range children {
		seen := map[string]bool{child.view.Key: true}
		for parent := child.view.Parent; parent != nil && !seen[*parent]; {
			above, inWave := byKey[*parent]
			if !inWave {
				break
			}
			seen[*parent] = true
			depth[child.view.Key]++
			parent = above.view.Parent
		}
	}
	ordered := slices.Clone(children)
	slices.SortStableFunc(ordered, func(a, b releasedChild) int { return cmp.Compare(depth[a.view.Key], depth[b.view.Key]) })
	return ordered
}

func underTodoChild(children []releasedChild) map[string]bool {
	byKey := make(map[string]releasedChild, len(children))
	for _, child := range children {
		byKey[child.view.Key] = child
	}
	under := make(map[string]bool, len(children))
	for _, child := range children {
		if !child.write {
			continue
		}
		seen := map[string]bool{child.view.Key: true}
		for parent := child.view.Parent; parent != nil && !seen[*parent]; {
			above, inWave := byKey[*parent]
			if !inWave {
				break
			}
			if !above.write {
				under[child.view.Key] = true
				break
			}
			seen[*parent] = true
			parent = above.view.Parent
		}
	}
	return under
}

func (s *server) releaseOutcome(ctx context.Context, children []releasedChild) ([]string, []HeldChild, error) {
	if s.pool == nil {
		return nil, nil, errors.New("record dependencies are unavailable")
	}
	var waitedOn []string
	for _, child := range children {
		waitedOn = append(waitedOn, child.view.BlockedBy...)
	}
	started, held := []string{}, []HeldChild{}
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := blockers.Load(ctx, tx, s.records, s.dispatchProject, waitedOn)
		if err != nil {
			return err
		}
		for _, child := range children {
			after, err := s.records.Issue(ctx, tx, child.view.Key)
			if err != nil {
				return err
			}
			switch {
			case startedByRelease(child.before, after):
				started = append(started, child.view.Key)
			case runsPhase(after):
			default:
				if unfinished := blockers.UnfinishedOf(rows, storetext.Strings(child.view.BlockedBy)); len(unfinished) > 0 {
					held = append(held, HeldChild{Issue: child.view.Key, BlockedBy: unfinished})
				}
			}
		}
		return nil
	})
	return started, held, err
}

func startedByRelease(before, after *record.Issue) bool {
	if !runsPhase(after) {
		return false
	}
	return before == nil || before.Phase == phase.Admitted || before.Generation != after.Generation
}

func runsPhase(issue *record.Issue) bool {
	return issue != nil && issue.Phase != phase.Admitted && issue.Phase != phase.Done
}

func (s *server) adoptReleasedChildren(w http.ResponseWriter, r *http.Request, tree string, children []releasedChild) bool {
	outside := recordedOutside(tree, children)
	if len(outside) == 0 {
		return true
	}
	result, err := s.apply(r.Context(), "api", requestFactID("waves/adopt"), intake.ChildAdoption{Tree: tree, Children: outside})
	if err != nil {
		s.logRequestFailure(r, err, "api: adopt the released children", "tree", tree)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not adopt the released children")
		return false
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return false
	}
	return true
}

func recordedOutside(tree string, children []releasedChild) []intake.AdoptedChild {
	var outside []intake.AdoptedChild
	for _, child := range children {
		if child.before != nil && child.before.Tree != tree {
			outside = append(outside, intake.AdoptedChild{Issue: child.view.Key, Parent: intake.ObservedIssue(child.view).Parent,
				Status: child.view.Status, BlockedBy: child.view.BlockedBy, Seq: child.view.LastSeq})
		}
	}
	return outside
}

func (s *server) phaseBackward(w http.ResponseWriter, r *http.Request) {
	var req PhaseBackwardRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID},
		field{"to", string(req.To)},
		field{"reason", req.Reason},
	) {
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if !validPhase(req.To) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_PHASE", "to is not a phase")
		return
	}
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
		if s.backwardReasonRefused(w, r, phase.Accepting, req.To, claim.RoleArchitect, req.Reason) {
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
	if s.backwardReasonRefused(w, r, longestPhase(), req.To, role, req.Reason) {
		return
	}
	var entry int64
	if machine, running := s.supervisor.Machine(grant.Claim); running {
		entry = machine.Claim().ServingEntry(role)
	}
	s.applyFact(w, r, requestFactID("phase/backward"),
		intake.BackwardMove{Issue: grant.Issue, Requester: role, To: req.To, Reason: req.Reason, ReturnTo: returnTo, By: grant.Claim, PhaseEntry: entry, Task: task}, PhaseBackwardResponse{})
}

func (s *server) backwardReasonRefused(w http.ResponseWriter, r *http.Request, from, to phase.Phase, by claim.Role, reason string) bool {
	code, why := backwardReasonRefusal(from, to, by, reason)
	if code == "" {
		return false
	}
	s.writeFailure(w, r, http.StatusConflict, code, why)
	return true
}

func backwardReasonRefusal(from, to phase.Phase, by claim.Role, reason string) (string, string) {
	over := dispatchbody.Check(record.LongestPost(coreworkflow.BackwardMoveReason(coreworkflow.Phase(from), coreworkflow.Phase(to), string(by), reason)))
	if over == nil {
		return "", ""
	}
	if dispatchbody.IsDecisionBlock(over) {
		return "BACKWARD_REASON_DECISION_BLOCK", fmt.Sprintf("the reason holds an ask block, and the move posts the reason on the issue as a comment, where nobody can answer one: %s; the move was not applied, so ask again with a reason that states what is wrong rather than asking a question", over)
	}
	return "BACKWARD_REASON_TOO_LONG", fmt.Sprintf("the reason makes a comment Dispatch refuses: %s; the move was not applied, so ask again with a shorter reason", over)
}

func longestPhase() phase.Phase {
	longest := phase.All[0]
	for _, p := range phase.All {
		if len(p) > len(longest) {
			longest = p
		}
	}
	return longest
}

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
	if over := dispatchbody.Check(record.LongestPost(fact.Message())); over != nil {
		if dispatchbody.IsDecisionBlock(over) {
			s.writeFailure(w, r, http.StatusBadRequest, "CLOSE_REASON_DECISION_BLOCK",
				fmt.Sprintf("the reason holds an ask block, and the close posts the reason on the issue as a comment, where nobody can answer one: %s; the close was not applied, so close again with a reason that states the decision rather than asking for it", over))
			return
		}
		s.writeFailure(w, r, http.StatusBadRequest, "CLOSE_REASON_TOO_LONG",
			fmt.Sprintf("the reason makes a comment Dispatch refuses: %s; shorten it", over))
		return
	}
	grant, recorded, ok := s.architectForIssue(w, r, req.GrantID, req.Issue)
	if !ok || !s.rootArchitectOf(w, r, grant, recorded, closeRootRoute) {
		return
	}
	fact.By, fact.Generation = grant.Claim, recorded.Generation
	if recorded.Phase == phase.Held {
		if s.refusedBeforeRead(w, r, fact) {
			return
		}
		if fact.Held, ok = s.heldRootRead(w, r, recorded); !ok {
			return
		}
	}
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

type acceptJudge func(ctx context.Context, tx pgx.Tx) (refusal *intake.Refusal, writes bool, err error)

type acceptAct struct {
	act, issue, status, route string
	judge                     acceptJudge
	written                   func(ctx context.Context, issue string)
	fact                      intake.Fact
	response                  any
}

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
			fmt.Sprintf("another status write holds the reading of %s that the %s write of its %s is due at, and the daemon could not post the comment that fences that write, so nothing was written or recorded: %v; retry %s",
				a.issue, a.status, a.act, err, a.act))
		return
	case errors.Is(err, errRereadAfterHeld):
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED",
			fmt.Sprintf("the Dispatch read of %s after another status write held the reading that the %s write of its %s was due at failed, so nothing was written or recorded: %v; retry %s",
				a.issue, a.status, a.act, err, a.act))
		return
	case errors.As(err, &dispatchError):
		if dispatchError.Status == http.StatusConflict && dispatchError.Code == dispatch.IssueChecksNotPassing {
			const code = "CLOSE_CHECKS_NOT_PASSING"
			s.log.Info("api: Dispatch refused a close for its checks; nothing was written or recorded", "issue", a.issue, "act", a.act, "code", code)
			s.writeFailure(w, r, http.StatusConflict, code,
				fmt.Sprintf("Dispatch refused the %s write of %s's %s: %s Nothing was written or recorded; record each check's pass, or change the issue's Verification document, then make the %s again",
					a.status, a.issue, a.act, dispatchError.Message, a.act))
			return
		}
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
		s.log.Error("api: an acceptance's status is written in Dispatch, and its fact could not be applied", "issue", a.issue, "act", a.act, "error", err)
	}
	back := s.writeBack(ctx, a, shown, written)
	if back == "" {
		s.retireSetBack(ctx, a, pending)
	}
	if err != nil {
		if back != "" {
			back = "." + back
		}
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED",
			fmt.Sprintf("the daemon could not record the %s of %s, and the daemon's log names the cause%s; the retry is safe, since the daemon refuses a second %s if it did record this one after all: retry %s",
				a.act, a.issue, back, a.act, a.act))
		return
	}
	s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message+back)
}

var (
	errQueueSetBack = errors.New("the request's set-back could not be queued")
	errUnsettled    = errors.New("Dispatch did not settle the write under its key") //nolint:staticcheck // ST1005: Dispatch is the service's proper name.
)

const keyedSendAttempts = 3

func (s *server) sendAcceptance(ctx context.Context, a acceptAct, shown dispatch.Issue) (dispatch.Issue, int64, dispatch.Issue, error) {
	var pending int64
	written, read, err := s.writeAtRead(ctx, shown, func(ctx context.Context, read dispatch.Issue) (dispatch.Issue, error) {
		write := dispatch.AcceptanceWrite{Key: acceptanceKey(a), Issue: a.issue, Status: a.status, Sequence: read.LastSeq}
		var written dispatch.Issue
		err := intake.WriteOwnStatus(ctx, s.pool, s.records, intake.OwnWrite{
			Asker:      record.OwnWriteAsker{Issue: a.issue, ReadingSeq: read.LastSeq, Status: a.status, Operation: write.Key},
			DropFailed: s.ownWriteDropFailed,
			Send: func(record.OwnWriteAsker, bool) (bool, error) {
				if shown.Status != "" && shown.Status != a.status {
					id, err := s.queueSetBack(ctx, write, shown.Status)
					if err != nil {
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
					return false, fmt.Errorf("%w: %v", errUnsettled, err)
				case dispatch.Committed:
					if written, err = s.committedStatus(ctx, write); err != nil {
						return false, fmt.Errorf("%w: %v", errUnsettled, err)
					}
					return false, nil
				}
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

func acceptanceKey(a acceptAct) string {
	return ownWriteKey(a.act, a.issue)
}

func (s *server) readAndJudge(ctx context.Context, issue string, judge acceptJudge) (*record.Issue, *intake.Refusal, bool, error) {
	var recorded *record.Issue
	var refusal *intake.Refusal
	writes := true
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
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

func moveNotTaken(recorded record.Issue, shown dispatch.Issue) bool {
	return shown.LastSeq > recorded.LastDispatchSeq && shown.Status != recorded.DispatchStatus && shown.Status != recorded.Status
}

func (s *server) statusMoverSince(ctx context.Context, issue string, seq int64) (*intake.StatusChange, error) {
	events, err := s.dispatch.EventsAfter(ctx, issue, seq)
	if err != nil {
		return nil, err
	}
	return intake.FirstStatusChange(events, false)
}

const statusWriteAttempts = 3

var (
	errStatusMoved          = errors.New("the issue's status moved since it was read")
	errChangedUnderEachRead = errors.New("the issue changed under each write")
	errRereadFailed         = errors.New("the issue could not be read again after it changed under the write")
	errFenceUnposted        = errors.New("the fence of the status write that held the reading was not posted")
	errRereadAfterHeld      = errors.New("the issue could not be read again after another status write held its reading")
)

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
	requester := claim.RoleArchitect
	if a.act == "close_root" {
		requester = ""
	}
	back, now, err := s.writeAtRead(ctx, read, func(ctx context.Context, read dispatch.Issue) (dispatch.Issue, error) {
		return s.sendOwnWrite(ctx, read, record.OwnWriteAsker{Issue: a.issue, ReadingSeq: read.LastSeq, Status: shown.Status,
			Requester: requester, Operation: ownWriteKey("write_back", a.issue)})
	})
	var unsettled *ownWriteUnsettled
	switch {
	case dispatch.Kept(err):
		s.log.Info("api: acceptance undo wrote nothing: Dispatch kept the issue as it stands, since a person later closed an ancestor", "issue", a.issue, "act", a.act, "dispatch", back.Status)
		return ""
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
	if failure := s.recordOwnStatusWrite(ctx, back, requester, ""); failure != nil {
		s.log.Warn("api: an acceptance's status was written back in Dispatch, but the record did not take the write; the event of the acceptance's own write may still reach it",
			"issue", a.issue, "act", a.act, "status", shown.Status, "code", failure.code, "reason", failure.message)
	}
	return ""
}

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
		return fmt.Sprintf("%s is not %s while these Dispatch issues below it are not done: %s. Dispatch's parent status rule refused the %s write, so nothing was recorded. "+
			"A parent is %s after every issue below it; an issue of another project is run by that project's daemon, and its own architect or a person moves it. "+
			"%s once each one is done",
			a.issue, verb, strings.Join(named, ", "), a.status, verb, again)
	}
	return fmt.Sprintf("%s is not %s while these Dispatch children of it in other projects are open: %s. Dispatch refused the %s write, so nothing was recorded. "+
		"A parent is %s after its children, a child of another project included; that project's daemon runs the child, and its own architect or a person moves it. "+
		"%s once each one is done or in icebox",
		a.issue, verb, strings.Join(named, ", "), a.status, verb, again)
}

type rootRoute struct{ code, forChild, rule, notOwner string }

var (
	gateRoute = rootRoute{code: "GATE_ROOT_ONLY",
		forChild: "the design gate belongs to the tree root %s; register it there",
		notOwner: "the design gate belongs to the tree root %s; its root architect registers it"}
	closeRootRoute = rootRoute{code: "ROOT_REQUIRED",
		forChild: "close_root ends the tree root %s. ", rule: record.EndChildRule,
		notOwner: "close_root ends the tree root %s; its root architect closes it"}
)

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

func (s *server) notUnder(w http.ResponseWriter, r *http.Request, op, key string, grant credential.Grant) {
	s.writeFailure(w, r, http.StatusForbidden, "ISSUE_NOT_OWNED", fmt.Sprintf("%s of %s is refused: the architect of %s takes it only on an issue under %s", op, key, grant.Issue, grant.Issue))
}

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

func (s *server) removedChildRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed. Write backlog, icebox or done on the child in Dispatch "+
		"(dispatch issue-update --issue <KEY> --status <status>). Add --reason when the status is done. "+
		"The daemon takes the move from the Dispatch event of that write. "+record.EndChildRule)
}

func (s *server) rerunChild(w http.ResponseWriter, r *http.Request) {
	tree, ok := s.childOfTree(w, r)
	if !ok {
		return
	}
	child := tree.issue
	if child.Phase != phase.Done {
		s.writeFailure(w, r, http.StatusConflict, "CHILD_RUNNING", s.childRunning(r.Context(), child))
		return
	}
	at := slices.IndexFunc(tree.members, func(member record.Issue) bool { return member.Key == child.Tree })
	if at < 0 {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the tree root")
		return
	}
	if root := tree.members[at]; root.Lingers() {
		s.writeFailure(w, r, http.StatusConflict, "TREE_LINGERING", fmt.Sprintf("the tree %s is lingering after it left the workflow, so %s cannot run in it again", root.Key, child.Key))
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	reading, ok := s.cachedIssueReader(rerunChildRoute.name)(w, r, child.Key)
	if !ok {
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

func rerunUntaken(child record.Issue, reading dispatch.Issue) string {
	return fmt.Sprintf("Dispatch shows %[1]s %[2]s, but the daemon's record took %[3]s: a move that the daemon has not taken yet. Nothing was written. "+
		"The daemon takes that move from its Dispatch event. Read %[1]s in Dispatch (dispatch read --issue %[1]s), decide on what it shows, "+
		"and call rerun_child again once the daemon has taken that move; the same call is refused this way while Dispatch's status and the daemon's record differ.",
		child.Key, reading.Status, child.DispatchStatus)
}

func (s *server) childRunning(ctx context.Context, child record.Issue) string {
	if s.dispatch != nil {
		shown, err := s.dispatch.IssueRow(ctx, child.Key)
		if err == nil && record.OutOfWorkflow(shown.Status) {
			return fmt.Sprintf("Dispatch shows %s for %s, but the daemon has not taken that move yet. The record still shows %s in phase %s. "+
				"Call rerun_child again when read_record shows %s at phase done. "+
				"If dispatch read --issue %s no longer shows %s, the daemon set the move back. "+
				"In that case, write backlog on %s first (dispatch issue-update --issue %s --status backlog). "+
				"The daemon sets back a phase worker's write and a write by an architect that does not own %s. "+
				"It also sets back a write of the status that Dispatch already showed.",
				shown.Status, child.Key, child.Key, child.Phase, child.Key, child.Key, shown.Status, child.Key, child.Key, child.Key)
		}
		if err != nil {
			s.log.Warn("api: rerun_child could not read the running child from Dispatch, so its refusal says to write backlog first", "issue", child.Key, "error", err)
		}
	}
	return fmt.Sprintf("%s is in phase %s, so rerun_child cannot run it again now. The restart of a running child is backlog, then rerun_child. "+
		"Write backlog on %s first (dispatch issue-update --issue %s --status backlog). Then call rerun_child again when read_record shows %s at phase done.",
		child.Key, child.Phase, child.Key, child.Key, child.Key)
}

type treeChild struct {
	issue   record.Issue
	members []record.Issue
	grant   credential.Grant
}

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
		if !strings.ContainsRune("0123456789abcdefABCDEF", character) {
			return false
		}
	}
	return true
}
