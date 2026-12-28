package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type GrantRequest struct {
	SessionID string `json:"sessionId"`
	Secret    string `json:"secret"`
	Tree      string `json:"tree"`
	Issue     string `json:"issue"`
}

type GrantResponse struct {
	GrantID   string `json:"grantId"`
	ExpiresAt string `json:"expiresAt"`
}

type Failure struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type refusalNoter interface{ noteRefusal(code string) }

func (s *server) writeFailure(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if noter, ok := w.(refusalNoter); ok {
		noter.noteRefusal(code)
	}
	s.writeAnswer(w, r, AnswerRefusal, status, Failure{Code: code, Error: redact.URLCredentials(message)})
}

func (s *server) refuse(w http.ResponseWriter, r *http.Request, status int, message string) {
	s.writeAnswer(w, r, AnswerRefusal, status, claim.Refusal{Message: redact.URLCredentials(message)})
}

func (s *server) requireFailureFields(w http.ResponseWriter, r *http.Request, fields ...field) bool {
	for _, f := range fields {
		if strings.TrimSpace(f.value) == "" {
			s.writeFailure(w, r, http.StatusBadRequest, "MISSING_FIELD", f.name+" is required")
			return false
		}
	}
	return true
}

func (s *server) grant(w http.ResponseWriter, r *http.Request) {
	var req GrantRequest
	if !s.readBody(w, r, &req, s.grantIdentityCheck) {
		return
	}
	switch {
	case req.Tree != "" || req.Issue != "":
		if s.requireFailureFields(w, r, field{"sessionId", req.SessionID}, field{"secret", req.Secret}, field{"tree", req.Tree}, field{"issue", req.Issue}) {
			s.claimGrant(w, r, req)
		}
	case req.SessionID != "" || req.Secret != "":
		if s.requireFailureFields(w, r, field{"sessionId", req.SessionID}, field{"secret", req.Secret}) {
			s.controllerSessionGrant(w, r, req)
		}
	case !s.operatorAuthorized(r):
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_OPERATOR_TOKEN", invalidOperatorToken)
	default:
		grant, err := s.grants.MintOperatorController(0)
		s.writeControllerGrant(w, r, grant, err)
	}
}

func (s *server) claimGrant(w http.ResponseWriter, r *http.Request, req GrantRequest) {
	machine, c, authenticated, err := s.claimForGrant(r.Context(), req.SessionID, req.Secret, req.Tree, req.Issue)
	if err != nil {
		s.logRequestFailure(r, err, "api: list claims to mint grant")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	if !authenticated {
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_SESSION_SECRET", claim.InvalidSecret.Message)
		return
	}
	if s.refuseIfStaleClaimFailure(w, r, c) {
		return
	}
	now := machine.Claim()
	if now.Generation != c.Generation {
		s.refuseStaleGeneration(w, r, "grant", BootToken{Claim: c.Token, Generation: c.Generation}, now.Generation)
		return
	}
	if s.refuseIfStaleClaimFailure(w, r, now) {
		return
	}
	ended, err := s.memberWorkEnded(r.Context(), c)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the claim's issue and tree root to mint grant")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	if ended != "" {
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_SESSION_SECRET", ended)
		return
	}
	grant, err := s.grants.Mint(c)
	if err != nil {
		s.log.Error("api: mint claim grant", "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	s.writeAnswer(w, r, AnswerGrant, http.StatusOK, GrantResponse{GrantID: grant.ID, ExpiresAt: grant.ExpiresAt.UTC().Format(timeFormat)})
}

// memberWorkEnded names why a tree member's claim may no longer work, or "" when it may. Its issue
// has left the workflow, or its tree's root closed done and lingers. Dispatch's verified close can
// pass while a child's done has not reached the record, so the child's old run is still live at the
// root's close; the root's leave queues each member's end_session, and until that row runs the old
// run could otherwise mint a grant. The answer is the one that claim gets once its session ends. A
// tree root's own claims are left to their own fences, and the workers the linger keeps are spared
// as workflow's beginLinger spares them: an open retro of the tree, and the worker of an open
// production check of the issue.
func (s *server) memberWorkEnded(ctx context.Context, c supervise.Claim) (string, error) {
	if s.pool == nil || s.records == nil || c.Issue == "" || c.Issue == c.Tree {
		return "", nil
	}
	var ended string
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		root, err := s.records.Issue(ctx, tx, c.Tree)
		if err != nil {
			return err
		}
		switch {
		case !record.InWorkflow(*issue):
			ended = fmt.Sprintf("%s has left the workflow (phase %s, status %s), so the work of %s ended and no grant is minted for it",
				c.Issue, issue.Phase, issue.Status, c.Token)
		case root != nil && root.Lingers() && (root.Status == record.DoneStatus || root.DispatchStatus == record.DoneStatus):
			ended = fmt.Sprintf("the root %s of %s closed done, so the work of %s ended and no grant is minted for it", c.Tree, c.Issue, c.Token)
		default:
			return nil
		}
		spared, err := s.lingerKeeps(ctx, tx, *issue, c.Token)
		if spared {
			ended = ""
		}
		return err
	})
	return ended, err
}

func (s *server) lingerKeeps(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token) (bool, error) {
	retros, err := s.records.OpenRetrosOfTree(ctx, tx, issue.Tree)
	if err != nil {
		return false, err
	}
	for _, retro := range retros {
		if retro.Agent == token {
			return true, nil
		}
	}
	checks, err := s.records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	for _, check := range checks {
		worker, err := record.CheckWorker(ctx, s.records, tx, issue.Key, issue.Project, check)
		if err != nil || worker == token {
			return err == nil, err
		}
	}
	return false, nil
}

func (s *server) claimForGrant(ctx context.Context, sessionID, secret, tree, issue string) (*supervise.Machine, supervise.Claim, bool, error) {
	current, found, err := s.supervisor.GrantClaim(ctx, issue, tree, sessionID)
	if err != nil || !found {
		return nil, supervise.Claim{}, false, err
	}
	m, held, ok := s.authenticated(current.Token, secret)
	return m, held, ok, nil
}

func (s *server) grantIdentityCheck(w http.ResponseWriter, r *http.Request, body []byte) bool {
	var id GrantRequest
	if json.Unmarshal(body, &id) != nil {
		return false
	}
	switch {
	case id.Tree != "" || id.Issue != "":
		if id.SessionID == "" || id.Secret == "" {
			return false
		}
		_, held, authenticated, err := s.claimForGrant(r.Context(), id.SessionID, id.Secret, id.Tree, id.Issue)
		if err != nil || !authenticated {
			return false
		}
		return s.refuseIfStaleClaimFailure(w, r, held)
	case id.SessionID != "" || id.Secret != "":
		return s.refuseIfStaleControllerSession(w, r, id.SessionID, id.Secret)
	default:
		return false
	}
}

const timeFormat = "2006-01-02T15:04:05.999999999Z07:00"

func (s *server) redeem(w http.ResponseWriter, r *http.Request, id string) (credential.Grant, bool) {
	grant, err := s.grants.Redeem(id)
	if errors.Is(err, credential.ErrExpired) {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_EXPIRED", "grant expired")
		return credential.Grant{}, false
	}
	if err != nil {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_UNAVAILABLE", "grant is unavailable")
		return credential.Grant{}, false
	}
	if grant.Controller {
		return grant, true
	}
	machine, holds := s.claimHolds(grant)
	if !holds {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return credential.Grant{}, false
	}
	if s.refuseIfStaleClaimFailure(w, r, machine.Claim()) {
		return credential.Grant{}, false
	}
	noteRequester(r.Context(), grant.Claim)
	return grant, true
}

const grantRevoked = "grant no longer belongs to an authenticated claim"

func (s *server) claimHolds(grant credential.Grant) (*supervise.Machine, bool) {
	machine, supervised := s.supervisor.Machine(grant.Claim)
	if !supervised || !s.grants.StillMatches(grant, machine.Claim()) {
		return nil, false
	}
	return machine, true
}

func (s *server) redeemIdentityCheck(w http.ResponseWriter, r *http.Request, body []byte) bool {
	var id struct {
		GrantID string `json:"grantId"`
	}
	if json.Unmarshal(body, &id) != nil || id.GrantID == "" {
		return false
	}
	grant, err := s.grants.Redeem(id.GrantID)
	if err != nil {
		return false
	}
	if grant.Controller {
		return false
	}
	machine, holds := s.claimHolds(grant)
	if !holds {
		return false
	}
	return s.refuseIfStaleClaimFailure(w, r, machine.Claim())
}

func (s *server) operatorAuthorized(r *http.Request) bool {
	given, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return s.operatorSet && bearer && secureBearerEqual(s.operatorHash, given)
}
