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

// OwedRequest is the body of POST /legion/v1/claims/owed: the claim the asking session holds,
// that session, and the secret the claim's registration issued it — the three fields
// claims/activity carries, and no generation, since the question changes nothing.
type OwedRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
}

// OwedResponse is the body POST /legion/v1/claims/owed answers: whether the claim owes work now,
// and what that work is called, as a person reads it in a reminder — "the testing phase of
// LEGION-208", "the production check of LEGION-208", "the retro beside the merge of LEGION-208",
// "the retro after the close of LEGION-208". Work is empty exactly when Owes is false, so a
// reminder renders the phrase it is given and never one of its own.
//
// Architect is the architect claim that owns the claim now (owningArchitect): the issue's own
// architect while its claim holds its role, else the nearest one above it whose claim does, else
// the tree root's. It is named for a phase worker whose issue the workflow records, whether or not
// the claim owes, and left out for an architect, the controller, a failed claim, a retired claim
// and an issue the workflow does not record. The reminder's architect notice goes to it
// (`tellArchitect` in packages/pi-shared/src/phase-reminder.ts), and so does the stall watch's
// notice of a stuck call (packages/pi-legion/src/stall-evidence.ts), so both reach the architect
// the daemon's own notices of the issue reach, without a read of the daemon's whole state.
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
	_, c, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		c, held, found, read := s.claimWithoutSecret(w, r, req.ClaimToken, "an owed request", "the owed request", true)
		if !read {
			return
		}
		failed := held && c.State == supervise.StateFailed && (c.Session == "" || c.HoldsSession(req.SessionID))
		retired := found && c.State == supervise.StateRetired && c.Session != "" && c.HoldsSession(req.SessionID)
		if (failed || retired) && provesTerminalClaim(c, req.Secret) {
			s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
			return
		}
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if c.Session != "" && !c.HoldsSession(req.SessionID) {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseIfStaleClaim(w, r, c) {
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
	var openedAt *time.Time
	if look := c.ServingCheck(); look.Look > 0 {
		openedAt = &look.OpenedAt
	}
	var held supervise.Claim
	position, err := s.handoffPosition(r.Context(), c.Issue, c.Role, c.Token, openedAt, &held, true)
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
	if position.issue != nil && !architect {
		err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			run, found, err := s.records.RunOfClaim(ctx, tx, c.Issue, position.issue.Generation, c.Token)
			if err != nil || !found || run.Wait == nil || run.Wait.EndedAt != nil {
				return err
			}
			cause, err := record.WaitEndCause(ctx, s.records, tx, *position.issue, run)
			if err == nil && cause == "" {
				answer.Wait = WaitViewOf(run)
			}
			return err
		})
		if err != nil {
			s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's wait")
			return
		}
	}
	s.writeAnswer(w, r, AnswerOwed, http.StatusOK, answer)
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
	issue := position.issue
	if issue == nil {
		return OwedResponse{}
	}
	nothing := OwedResponse{Architect: owner}
	if look := c.ServingCheck(); look.Look > 0 {
		if check := position.check; check != nil && check.Open() && check.LookOpen && check.Looks == look.Look &&
			check.NamedBy(look.OpenedAt) && check.IsReportRole(c.Role) {
			return OwedResponse{Owes: true, Work: "the production check of " + issue.Key, Architect: owner}
		}
	}
	if run := servedRetroRun(c, c.Token, position.retro); run > 0 {
		if retro := position.retro; retro != nil && retro.Open() && retro.Generation == run && retro.Agent == c.Token {
			return OwedResponse{Owes: true, Work: "the " + record.RetroName(*issue, run) + " of " + issue.Key, Architect: owner}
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
	entered := position.roleEntry(role).Entry.Entry
	if !position.stands(role, entered) {
		return nothing
	}
	serving, entry, _ := position.claimServes(c, role, entered)
	row := position.roleRow(role)
	if !record.PhaseOwed(serving, issue.Generation, entry, entered, row.Completed(),
		record.MergeForwardHolds(position.pullRequest, *issue, position.runs, at, role),
		record.MergedInMerging(position.pullRequest, at)) {
		return nothing
	}
	return OwedResponse{Owes: true, Work: fmt.Sprintf("the %s phase of %s", at, issue.Key), Architect: owner}
}
