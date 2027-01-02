package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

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
	s.waitForRequester(r.Context(), fact)
	s.applyWaitedFact(w, r, eventID, fact, response)
}

func (s *server) applyWaitedFact(w http.ResponseWriter, r *http.Request, eventID string, fact intake.Fact, response any) {
	if s.pool == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	result, err := s.applyThrough(r.Context(), "api", eventID, fact)
	if err != nil {
		s.logRequestFailure(r, err, "api: apply the fact of a fact route", "event", eventID)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply fact")
		return
	}
	if result.Refusal != nil {
		s.writeRefusal(w, r, result.Refusal)
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, response)
}

// gateRouteRemoved is the whole answer of the former design-gate registration route. Dispatch
// reads the approval of an issue's documents itself, so a released plugin that still calls the
// route shows its operator this text, and the daemon records nothing.
const gateRouteRemoved = "This route is removed: Dispatch reads the approval; there is nothing to register. " +
	"Request approval of the issue's documents in Dispatch. Legion starts the work that needs the approval when a person approves."

func (s *server) removedGateRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", gateRouteRemoved)
}

func (s *server) documentOfIssue(w http.ResponseWriter, r *http.Request, artifactID, issue, operation string, version int) (dispatch.Approval, bool) {
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return dispatch.Approval{}, false
	}
	approval, err := s.registrationApproval(r.Context(), artifactID)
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
		issue, err := s.dispatch.IssueRow(r.Context(), key)
		path := dispatch.IssueRowPath(key)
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
	move := intake.BackwardMove{Issue: grant.Issue, To: req.To, Reason: req.Reason, ReturnTo: returnTo, By: grant.Claim}
	s.waitForRequester(r.Context(), move)
	task, role, planned, err := s.taskOfAgent(r.Context(), grant.Issue, grant.Claim)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	served, holds := s.claimHolds(grant)
	if !holds {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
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
	move.Requester, move.Task = role, task
	move.PhaseEntry, move.Generation = served.ServingEntry(role), served.ServingRun()
	s.applyWaitedFact(w, r, requestFactID("phase/backward"), move, PhaseBackwardResponse{})
}

func (s *server) backwardReasonRefused(w http.ResponseWriter, r *http.Request, from, to phase.Phase, by claim.Role, reason string) bool {
	code, why := backwardReasonRefusal(from, to, by, reason, dispatch.DaemonSession(s.dispatchProject))
	if code == "" {
		return false
	}
	s.writeFailure(w, r, http.StatusConflict, code, why)
	return true
}

func backwardReasonRefusal(from, to phase.Phase, by claim.Role, reason, daemonSession string) (string, string) {
	over := record.CheckNewNotice(coreworkflow.BackwardMoveReason(coreworkflow.Phase(from), coreworkflow.Phase(to), string(by), reason), daemonSession)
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
		judge = func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
			return s.acceptance.SignOffRefusal(ctx, tx, fact)
		}
	}
	s.accept(w, r, acceptAct{act: "sign_off", issue: req.Issue, judge: judge, route: "signoff", fact: fact, response: SignOffResponse{}})
}

const closeRequest = "close request"

func (s *server) closeRoot(w http.ResponseWriter, r *http.Request) {
	var req RootCloseRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", provenGrant(r, &req.GrantID)}, field{"issue", req.Issue}, field{"reason", req.Reason}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	fact := intake.CloseRoot{Issue: req.Issue, Reason: req.Reason}
	if over := record.CheckNewNotice(fact.Message(), dispatch.DaemonSession(s.dispatchProject)); over != nil {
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
	if !ok || !s.architectOwns(w, r, grant, recorded, closeRequest) {
		return
	}
	fact.By, fact.Generation = grant.Claim, recorded.Generation
	var judge acceptJudge
	if s.acceptance != nil {
		judge = func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
			return s.acceptance.CloseRootRefusal(ctx, tx, fact)
		}
	}
	s.accept(w, r, acceptAct{act: closeRequest, issue: req.Issue, judge: judge, route: "roots-close", fact: fact, response: EmptyResponse{}})
}

type acceptJudge func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error)

type acceptAct struct {
	act, issue, route string
	judge             acceptJudge
	fact              intake.Fact
	response          any
}

func (s *server) accept(w http.ResponseWriter, r *http.Request, a acceptAct) {
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	defer s.issueLocks.Accept(a.issue)()
	refusal, err := s.judgeAct(r.Context(), a.judge)
	if err != nil {
		s.log.Error("api: an acceptance's record could not be read to judge it; nothing was recorded", "issue", a.issue, "act", a.act, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("the daemon could not read its record of %s to judge this %s, so nothing was recorded. The daemon's log names the cause; retry %s", a.issue, a.act, a.act))
		return
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	result, err := s.apply(r.Context(), "api", requestFactID(a.route), a.fact)
	if err != nil {
		s.log.Error("api: an acceptance's fact could not be applied", "issue", a.issue, "act", a.act, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED",
			fmt.Sprintf("the daemon could not record the %s of %s, and the daemon's log names the cause; the retry is safe, since the daemon refuses a second %s if it did record this one after all: retry %s",
				a.act, a.issue, a.act, a.act))
		return
	}
	if result.Refusal != nil {
		s.writeRefusal(w, r, result.Refusal)
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, a.response)
}

func (s *server) judgeAct(ctx context.Context, judge acceptJudge) (*intake.Refusal, error) {
	if judge == nil {
		return nil, nil
	}
	var refusal *intake.Refusal
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = judge(ctx, tx)
		return err
	})
	return refusal, err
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

// planNotOwned is an issue whose plan belongs to the architect of another issue than the caller's.
type planNotOwned struct {
	op, issue, owner, caller string
}

// refuse answers ISSUE_NOT_OWNED, naming tasks, the tasks of the issue that op would change or
// remove, where the daemon read them.
func (n planNotOwned) refuse(s *server, w http.ResponseWriter, r *http.Request, tasks []string) {
	of := n.issue
	switch len(tasks) {
	case 0:
	case 1:
		of = "task " + tasks[0] + " of " + n.issue
	default:
		of = "tasks " + strings.Join(tasks, ", ") + " of " + n.issue
	}
	s.writeFailure(w, r, http.StatusForbidden, "ISSUE_NOT_OWNED", fmt.Sprintf(
		"%s of %s belongs to the architect of %s, not the architect of %s, so nothing changed: an architect changes the tasks of its own issue and of a child that runs no architect of its own.",
		n.op, of, n.owner, n.caller))
}

// ownsPlanOf reports whether the grant is the architect that owns the plan of recorded. Where it is
// not, it answers ISSUE_NOT_OWNED naming the issue alone and returns the refusal, which the caller
// may answer again naming the tasks it changes.
func (s *server) ownsPlanOf(w http.ResponseWriter, r *http.Request, grant credential.Grant, recorded record.Issue, op string) (*planNotOwned, bool) {
	return s.ownsPlanFrom(w, r, grant, recorded.Key, recorded.Tree, op, func(context.Context, pgx.Tx) (*record.Issue, error) {
		return &recorded, nil
	})
}

func (s *server) ownsUnrecordedPlanOf(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue string, above []string, op string) (*planNotOwned, bool) {
	return s.ownsPlanFrom(w, r, grant, issue, grant.Tree, op, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		for _, key := range slices.Concat(above, []string{grant.Tree}) {
			recorded, err := s.records.Issue(ctx, tx, key)
			if err != nil || recorded != nil && recorded.Tree == grant.Tree {
				return recorded, err
			}
		}
		return nil, nil
	})
}

func (s *server) ownsPlanFrom(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue, tree, op string,
	start func(context.Context, pgx.Tx) (*record.Issue, error)) (*planNotOwned, bool) {
	var owner string
	var architect claim.Token
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		from, err := start(ctx, tx)
		if err != nil {
			return err
		}
		if from == nil {
			owner = tree
			architect, err = claim.NewToken(s.project, tree, claim.RoleArchitect)
			return err
		}
		walk, err := record.ReadOwnerWalk(ctx, s.records, tx, s.project, from.Tree)
		if err != nil {
			return err
		}
		owner = walk.Owner(*from, false)
		architect, err = walk.Architect(*from, false)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the architect that owns the issue's plan", "issue", issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not read the architect that owns the plan of %s", issue))
		return nil, false
	}
	if architect != grant.Claim {
		refusal := &planNotOwned{op: op, issue: issue, owner: owner, caller: grant.Issue}
		refusal.refuse(s, w, r, nil)
		return refusal, false
	}
	return nil, true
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

// These two messages name only what a managing architect can do in Dispatch itself. A released
// v35.2.2 session was measured unable to park a running child or resume a parked one; Dispatch
// now lets the proven session that parked a child move it back to todo while its parent is
// unchanged and it can run (requireManagingParentPark in Dispatch's issue_managing_park.go), and
// refuses every other restart with "only a person or the project's controller". The other move
// an architect makes itself is setting a child that has NEVER started to todo, with its own label.
func (s *server) removedWaveReleaseRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route no longer starts a child. "+
		"Read the child in Dispatch. If you are its current managing architect and the child has not started yet, "+
		"standing at backlog or triage and never run, start it yourself: give it its own `legion` label and set it to todo with "+
		"`dispatch issue-update --issue <child> --labels-add legion --status todo`, since admission needs the child's own label. "+
		ownParkResumeWords+
		"Any other child that has already started, or that anyone else stopped or paused, is not yours to move: "+
		"ask the project controller with escalate, or a person.")
}

func (s *server) removedChildRerunRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route no longer restarts a child. "+
		"Read the child in Dispatch. "+ownParkResumeWords+
		"Any other child that has already started, or that anyone else stopped or paused, "+
		"is not yours to restart: Dispatch takes that move only from a person or the project's controller. "+
		"Ask for it with escalate, naming the child, and say why in a Dispatch comment on the child.")
}

// ownParkResumeWords is the one restart Dispatch takes from a managing architect.
const ownParkResumeWords = "A child you parked in backlog yourself can go back to todo from the same proven session " +
	"while its parent is unchanged and it can run: `dispatch issue-update --issue <child> --status todo`. "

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
