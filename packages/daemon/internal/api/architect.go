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
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type EmptyResponse struct{}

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

type GateRegisterResponse struct{}

type PhaseBackwardRequest struct {
	GrantID  string      `json:"grantId"`
	To       phase.Phase `json:"to"`
	Reason   string      `json:"reason"`
	Issue    string      `json:"issue,omitempty"`
	ReturnTo *int        `json:"returnTo,omitempty"`
	Task     string      `json:"task,omitempty"`
}

type PhaseBackwardResponse struct{}

type SignOffRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task,omitempty"`
}

type SignOffResponse struct{}

type RootCloseRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Reason  string `json:"reason"`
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
	if s.pool == nil || s.records == nil {
		return nil, false, errors.New("record dependencies are unavailable")
	}
	err = store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if recorded, err = s.records.Issue(ctx, tx, issue); err != nil || recorded == nil {
			return err
		}
		owned, err = record.ArchitectOfTree(ctx, s.records, tx, architect, *recorded)
		return err
	})
	if err != nil || recorded == nil {
		return nil, false, err
	}
	return recorded, owned, nil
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
	approval, ok := s.documentOfIssue(w, r, artifactID, req.Issue, "register_gate", req.Version)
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
			return nil, &readFailure{what: fmt.Sprintf("the reviews of %s for version %d", artifactID, req.Version),
				err: err, artifact: artifactID, version: req.Version}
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
	current, path, err := dispatch.ReadIssueRowWithPath(r.Context(), s.dispatch, issue)
	if err == nil {
		err = registrationIssueReadError(current, path)
	}
	if err != nil {
		s.refuseFailedRead(w, r, &readFailure{what: issue, err: err})
		return dispatch.Issue{}, false
	}
	return current, true
}

func (s *server) documentOfIssue(w http.ResponseWriter, r *http.Request, artifactID, issue, operation string, version int) (dispatch.Approval, bool) {
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return dispatch.Approval{}, false
	}
	approval, err := s.registrationApproval(r.Context(), artifactID)
	if err == nil && operation == "register_gate" {
		intake.LogRefusedApproval(s.log, artifactID, approval, "read", "approval")
	}
	switch {
	case dispatch.Missing(err), err == nil && approval.IssueKey != issue:
		s.writeFailure(w, r, http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE", fmt.Sprintf("%s is not a document of %s", artifactID, issue))
		return dispatch.Approval{}, false
	case err != nil:
		s.refuseDispatchRead(w, r, fmt.Sprintf("the approval of %s for version %d", artifactID, version), operation, err,
			artifactVersionFields(artifactID, version)...)
		return dispatch.Approval{}, false
	}
	return approval, true
}

func (s *server) treeChain(w http.ResponseWriter, r *http.Request, key string, issue dispatch.Issue, tree string, read issueReader) bool {
	project := claim.ProjectOfKey(key)
	var why string
	var below []string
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
			return true
		}
		below = append(below, *parent)
		ancestor, found := read(w, r, *parent)
		if !found {
			return false
		}
		parent = ancestor.Parent
	}
	s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", fmt.Sprintf("%s is outside the architect tree %s%s", key, tree, why))
	return false
}

type issueReader func(w http.ResponseWriter, r *http.Request, key string) (dispatch.Issue, bool)

func (s *server) cachedIssueReader(operation string) issueReader {
	registration := operation == registerPlanRoute
	seen := map[string]dispatch.Issue{}
	var listed map[string]dispatch.IssueSummary
	var listErr error
	return func(w http.ResponseWriter, r *http.Request, key string) (dispatch.Issue, bool) {
		if issue, read := seen[key]; read {
			return issue, true
		}
		var issue dispatch.Issue
		var path string
		var err error
		if registration {
			issue, path, err = dispatch.ReadIssueRowWithPath(r.Context(), s.dispatch, key)
		} else {
			issue, err = s.dispatch.IssueRow(r.Context(), key)
		}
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
				if registration {
					listing := "the project listing did not include the issue"
					if listErr != nil {
						listing = "the project listing also failed (" + dispatch.ReadFailureDetail(listErr) + ")"
					}
					s.refuseDispatchReadDetail(w, r, key, operation, dispatch.ReadFailureDetail(err)+", and "+listing)
					return dispatch.Issue{}, false
				}
				listing := "does not carry it"
				if listErr != nil {
					listing = fmt.Sprintf("failed too (%v)", listErr)
				}
				s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch read of %s failed (%v), and the project listing %s; retry %s", key, err, listing, operation))
				return dispatch.Issue{}, false
			}
			issue = summary.Issue()
			path = ""
		}
		if registration {
			if invalid := registrationIssueReadError(issue, path); invalid != nil {
				if err != nil {
					detail := dispatch.ReadFailureDetail(err) + ", and the project listing returned an invalid issue (" + dispatch.ReadFailureDetail(invalid) + ")"
					s.refuseDispatchReadDetail(w, r, key, operation, detail)
				} else {
					s.refuseDispatchRead(w, r, key, operation, invalid)
				}
				return dispatch.Issue{}, false
			}
		}
		if err != nil {
			var detail any = err
			if registration {
				detail = dispatch.ReadFailureDetail(err)
			}
			s.log.Warn("api: Dispatch's read of an issue failed, so the architect's operation read it from the project listing", "issue", key, "operation", operation, "error", detail)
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

func (s *server) removedRetryRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route (POST /legion/v1/phase/retry, retry_or_escalate) is removed; to retry a failed worker, use legion claims retry for that worker.")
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
	if failure := s.recordOwnStatusWrite(ctx, back, requester); failure != nil {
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
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed. "+record.EndChildRule)
}

// The three routes this change retires answer the same way the two retired before them do: a 410
// naming the operation's own replacement, not a bare 404. A released plugin shows this body to its
// operator whole, which is why the words are the transition rather than a courtesy.
func (s *server) removedStatusRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route no longer writes an issue's status. "+
		"Dispatch holds the only status now: write it there with `dispatch issue-update --issue <issue> --status <status>`. "+
		"Dispatch takes that write under its own authority check, so it answers for the session making it rather than for this daemon.")
}

// These two messages name only what a released v35.2.2 session was measured to be able to do.
// INFRA-3570's owner gave the child case a meaning gated on the released command being verified,
// and the measurement contradicted half of it: the managing architect can NEITHER park a running
// child NOR resume a parked one. Dispatch refuses both with "only a person or the project's
// controller", so wording that offered park-and-resume would have sent an operator into two
// refusals. What was driven end to end is one thing: the current managing architect, from a proven
// session, setting a child that has NEVER started to todo.
func (s *server) removedWaveReleaseRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route no longer starts a child. "+
		"Read the child in Dispatch. If you are its current managing architect and the child has not started yet, "+
		"standing at backlog or triage and never run, start it yourself with "+
		"`dispatch issue-update --issue <child> --status todo`. "+
		"A child that has already started, or that anyone stopped or paused, is not yours to move: "+
		"ask the project controller with escalate, or a person.")
}

func (s *server) removedChildRerunRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route no longer restarts a child. "+
		"Read the child in Dispatch. A child that has already started, or that anyone stopped or paused, "+
		"is not yours to restart: Dispatch takes that move only from a person or the project's controller. "+
		"Ask for it with escalate, naming the child, and say why in a Dispatch comment on the child.")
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
