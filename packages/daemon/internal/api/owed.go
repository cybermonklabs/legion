package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// /legion/v1/claims/task`, claimTask); the daemon sends no task because an agent is silent. An
// architect is answered nothing there, as the controller is everywhere: it works no phase, and the
// retro its owner does (owedBy) is a fact of that record.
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
	if (!isPhaseWorker(c.Role) && !architect) || (architect && s.pool == nil) {
		s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
		return
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no issue record, so it cannot say what this claim owes")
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
	answer := owedBy(c, position, owner)
	if position.issue != nil {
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

//     that entry's task itself (a queued delivery or the owed-entry repair), so the claim
//     stands level once a turn confirms that task. The entry read is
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
)

func owedOf(c supervise.Claim, position completionPosition, owner claim.Token) (OwedResponse, owedKind) {
	issue := position.issue
	if issue == nil {
		return OwedResponse{}, owedNone
	}
	nothing := OwedResponse{Architect: owner}
	if look := c.ServingCheck(); look.Look > 0 {
		if check := position.check; check != nil && check.Open() && check.LookOpen && check.Looks == look.Look &&
			check.NamedBy(look.OpenedAt) && check.IsReportRole(c.Role) {
			return OwedResponse{Owes: true, Work: "the production check of " + issue.Key, Architect: owner}, owedLook
		}
	}
	if run := servedRetroRun(c, c.Token, position.retro); run > 0 {
		if retro := position.retro; retro != nil && retro.Open() && retro.Generation == run && retro.Agent == c.Token {
			return OwedResponse{Owes: true, Work: "the " + record.RetroName(*issue, run) + " of " + issue.Key, Architect: owner}, owedRetro
		}
	}
	at := position.phase
	role := position.stepRole(c.Role)
	if role == claim.RoleArchitect {
		return nothing, owedNone
	}
	works := issue.RunsAt(at, role)
	notTheStepsWorker := position.stepClaim != "" && c.Token != "" && c.Token != position.stepClaim
	if position.lingers || !works || notTheStepsWorker {
		return nothing, owedNone
	}
	entered := position.roleEntry(role).Entry.Entry
	if !position.stands(role, entered) {
		return nothing, owedNone
	}
	serving, entry, _ := position.claimServes(c, role, entered)
	row := position.roleRow(role)
	if !record.PhaseOwed(serving, issue.Generation, entry, entered, row.Completed(),
		record.MergeForwardHolds(position.pullRequest, *issue, position.runs, at, role),
		record.MergedInMerging(position.pullRequest, at)) {
		return nothing, owedNone
	}
	return OwedResponse{Owes: true, Work: fmt.Sprintf("the %s phase of %s", at, issue.Key), Architect: owner}, owedPhase
}
