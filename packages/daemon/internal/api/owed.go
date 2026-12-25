package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type OwedRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
}

type OwedResponse struct {
	Owes      bool        `json:"owes"`
	Work      string      `json:"work"`
	Architect claim.Token `json:"architect,omitempty"`
	Wait      *WaitView   `json:"wait,omitempty"`
}

func (s *server) claimOwed(w http.ResponseWriter, r *http.Request) {
	var req OwedRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		return
	}
	_, c, ok := s.askingClaim(w, r, req.ClaimToken, req.SessionID, req.Secret, AnswerOwed, OwedResponse{},
		"an owed request", "the owed request")
	if !ok {
		return
	}
	architect := c.Role == claim.RoleArchitect
	if s.pool == nil && (architect || !isPhaseWorker(c.Role)) {
		s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
		return
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no issue record, so it cannot say what this claim owes")
		return
	}
	native, matched, err := s.nativeTaskOwed(r.Context(), c)
	if err != nil {
		s.logRequestFailure(r, err, "api: the claim's task launch could not be read for what it owes", "claim", req.ClaimToken)
		s.writeFailure(w, r, http.StatusServiceUnavailable, "TASK_OWED_UNAVAILABLE", "could not read what the claim's task launch owes")
		return
	}
	if !matched && !architect && !isPhaseWorker(c.Role) {
		s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
		return
	}
	position, err := s.claimPosition(r.Context(), c)
	if err != nil {
		s.logRequestFailure(r, err, "api: the record of a claim's issue could not be read for what it owes", "claim", req.ClaimToken)
		s.refuse(w, r, http.StatusInternalServerError, "read the issue record: "+err.Error())
		return
	}
	var owner claim.Token
	if position.issue != nil && !architect {
		if owner, err = s.owningArchitect(r.Context(), *position.issue); err != nil {
			s.logRequestFailure(r, err, "api: the architect that owns a claim could not be read for what it owes", "claim", req.ClaimToken)
			s.refuse(w, r, http.StatusInternalServerError, "read the architect that owns the claim: "+err.Error())
			return
		}
	}
	decision := native
	if matched {
		decision.answer.Architect = owner
	} else {
		decision = resolvePositionalOwed(c, position, owner)
	}
	answer := decision.answer
	if position.issue != nil && answer.Wait == nil {
		run, standing, err := s.claimRun(r.Context(), c, *position.issue)
		if err != nil {
			s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's wait")
			return
		}
		if standing {
			answer.Wait = WaitViewOf(*run)
		}
	}
	s.writeAnswer(w, r, AnswerOwed, http.StatusOK, answer)
}

func (s *server) askingClaim(w http.ResponseWriter, r *http.Request, token claim.Token, session, secret string, answer AnswerID, nothing any,
	one, the string,
) (*supervise.Machine, supervise.Claim, bool) {
	m, c, ok := s.authenticated(token, secret)
	if !ok {
		c, held, found, read := s.claimWithoutSecret(w, r, token, one, the, true)
		if !read {
			return nil, supervise.Claim{}, false
		}
		failed := held && c.State == supervise.StateFailed && (c.Session == "" || c.HoldsSession(session))
		retired := found && c.State == supervise.StateRetired && c.Session != "" && c.HoldsSession(session)
		if (failed || retired) && provesTerminalClaim(c, secret) {
			s.writeAnswer(w, r, answer, http.StatusOK, nothing)
			return nil, supervise.Claim{}, false
		}
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return nil, supervise.Claim{}, false
	}
	if c.Session != "" && !c.HoldsSession(session) {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return nil, supervise.Claim{}, false
	}
	if s.refuseIfStaleClaim(w, r, c) {
		return nil, supervise.Claim{}, false
	}
	return m, c, true
}

func (s *server) claimPosition(ctx context.Context, c supervise.Claim) (completionPosition, error) {
	var openedAt *time.Time
	if look := c.ServingCheck(); look.Look > 0 {
		openedAt = &look.OpenedAt
	}
	var held supervise.Claim
	return s.handoffPosition(ctx, c.Issue, c.Role, c.Token, openedAt, &held, true)
}

func (s *server) claimRun(ctx context.Context, c supervise.Claim, issue record.Issue) (*record.Run, bool, error) {
	var held *record.Run
	standing := false
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := s.records.RunOfClaim(ctx, tx, c.Issue, issue.Generation, c.Token)
		if err != nil || !found {
			return err
		}
		held = &run
		if run.Wait == nil || run.Wait.EndedAt != nil {
			return nil
		}
		cause, err := record.WaitEndCause(ctx, s.records, tx, issue, run)
		standing = err == nil && cause == ""
		return err
	})
	return held, standing, err
}

func (s *server) owningArchitect(ctx context.Context, issue record.Issue) (claim.Token, error) {
	var owner claim.Token
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		walk, err := record.ReadOwnerWalk(ctx, s.records, tx, s.project, issue.Tree)
		if err != nil {
			return err
		}
		owner, err = walk.Architect(issue, false)
		return err
	})
	return owner, err
}

func owedBy(c supervise.Claim, position completionPosition, owner claim.Token) OwedResponse {
	answer, _ := owedOf(c, position, owner)
	return answer
}

type owedKind int

const (
	owedNone owedKind = iota
	owedLook
	owedRetro
	owedPhase
	owedLaunch
)

type owedIdentity struct {
	kind       owedKind
	issue      string
	generation uint64
	role       claim.Role
	phase      phase.Phase
	task       string
	place      record.TaskPlace
	starts     int64
	entry      int64
	openedAt   time.Time
	attempt    string
	launch     uint64
}

type owedDecision struct {
	answer   OwedResponse
	identity owedIdentity
}

func resolvedOwed(work string, architect claim.Token, identity owedIdentity) owedDecision {
	return owedDecision{answer: OwedResponse{Owes: true, Work: work, Architect: architect}, identity: identity}
}

func owedOf(c supervise.Claim, position completionPosition, owner claim.Token) (OwedResponse, owedKind) {
	resolved := resolvePositionalOwed(c, position, owner)
	return resolved.answer, resolved.identity.kind
}

func resolvePositionalOwed(c supervise.Claim, position completionPosition, owner claim.Token) owedDecision {
	issue := position.issue
	if issue == nil {
		return owedDecision{}
	}
	nothing := owedDecision{answer: OwedResponse{Architect: owner}}
	if look := c.ServingCheck(); look.Look > 0 {
		if check := position.check; check != nil && check.Open() && check.LookOpen && check.Looks == look.Look &&
			check.NamedBy(look.OpenedAt) && check.IsReportRole(c.Role) {
			return resolvedOwed("the production check of "+issue.Key, owner, owedIdentity{
				kind: owedLook, issue: issue.Key, openedAt: check.OpenedAt, entry: int64(check.Looks),
			})
		}
	}
	if run := servedRetroRun(c, c.Token, position.retro); run > 0 {
		if retro := position.retro; retro != nil && retro.Open() && retro.Generation == run && retro.Agent == c.Token {
			return resolvedOwed("the "+record.RetroName(*issue, run)+" of "+issue.Key, owner, owedIdentity{
				kind: owedRetro, issue: issue.Key, generation: run,
			})
		}
	}
	at := position.phase
	role := position.stepRole(c.Role)
	if role == claim.RoleArchitect {
		return nothing
	}
	works := issue.RunsAt(at, role)
	notTheStepsWorker := position.stepClaim != "" && c.Token != "" && c.Token != position.stepClaim
	if position.lingers || !works || notTheStepsWorker {
		return nothing
	}
	run := position.roleEntry(role)
	entered := run.Entry.Entry
	if !position.stands(role, entered) {
		return nothing
	}
	serving, entry, _ := position.claimServes(c, role, entered)
	row := position.roleRow(role)
	if !record.PhaseOwed(serving, issue.Generation, entry, entered, row.Completed(),
		record.MergedInMerging(position.pullRequest, at)) {
		return nothing
	}
	return resolvedOwed(fmt.Sprintf("the %s phase of %s", at, issue.Key), owner, owedIdentity{
		kind: owedPhase, issue: issue.Key, generation: serving, role: role, phase: at,
		task: position.task, place: position.at, starts: run.Ref.Starts(), entry: entered,
	})
}

func (s *server) nativeTaskOwed(ctx context.Context, c supervise.Claim) (owedDecision, bool, error) {
	launches, err := store.TaskWaitLaunches(ctx, s.pool, c.Token, c.Generation, c.Session)
	if err != nil {
		return owedDecision{}, false, err
	}
	if len(launches) == 0 {
		exact, err := store.TaskClaimHeld(ctx, s.pool, c.Token)
		return owedDecision{}, exact, err
	}
	client, ok := s.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return owedDecision{}, true, errors.New("the daemon has no current task launch authority")
	}
	var current store.SavedTaskLaunch
	for _, launch := range launches {
		eligible, err := client.TaskLaunchEligible(ctx, launch.TaskLaunch, c.Session, launch.TaskLaunchProof)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && (refusal.Status == http.StatusConflict || refusal.Status == http.StatusNotFound) {
			continue
		}
		if err != nil {
			return owedDecision{}, true, err
		}
		if !eligible {
			continue
		}
		held, err := store.TaskDeliveryHeld(ctx, s.pool, launch.TaskLaunch, launch.TaskLaunchProof, c.Token, c.Generation, c.Session)
		if err != nil {
			return owedDecision{}, true, err
		}
		if !held {
			continue
		}
		if current.BindingID != "" {
			return owedDecision{}, true, errors.New("the claim has more than one current task launch")
		}
		current = launch
	}
	if current.BindingID == "" {
		return owedDecision{}, true, nil
	}
	decision := resolvedOwed(fmt.Sprintf("task %s of %s", current.Task, current.Issue), "", owedIdentity{
		kind: owedLaunch, issue: current.Issue, generation: current.ProcessGeneration, task: current.Task,
		attempt: current.Attempt, launch: current.Launch,
	})
	if current.Issue != c.Issue {
		return decision, true, nil
	}
	snapshot, err := client.WorkflowSnapshot(ctx, current.Issue)
	if err != nil {
		return owedDecision{}, true, err
	}
	for _, waiting := range snapshot.TaskWaits() {
		if waiting.Current && waiting.Task == current.Task && waiting.Attempt == current.Attempt &&
			waiting.Launch == current.Launch && waiting.Session == current.Session {
			decision.answer.Wait = &WaitView{ID: waiting.ID, Issue: current.Issue, Generation: c.ServingRun(), Claim: c.Token,
				Kind: "task", Task: waiting.Task, TaskAttempt: waiting.Attempt, TaskLaunch: waiting.Launch, WaitingOn: waiting.WaitingOn,
				WakeAt: waiting.WakeAt, DeclaredAt: waiting.DeclaredAt}
			break
		}
	}
	return decision, true, nil
}
