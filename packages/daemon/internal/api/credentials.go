package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// GrantRequest is a request to mint one short-lived grant, in one of three forms. The claim form
// preserves the shipped route wire shape: a registered pane identifies its session, tree, issue,
// and capability secret. The controller-session form is the session registered with the current
// controller capability and its registration secret, with no tree and no issue (the shipped
// controller form, credentials.ts:26-47). An empty form is the operator's and must instead carry
// the operator bearer header.
type GrantRequest struct {
	SessionID string `json:"sessionId"`
	Secret    string `json:"secret"`
	Tree      string `json:"tree"`
	Issue     string `json:"issue"`
}

// GrantResponse is the bearer handle a pane stores in its per-command grant file.
type GrantResponse struct {
	GrantID   string `json:"grantId"`
	ExpiresAt string `json:"expiresAt"`
}

// Failure is the refusal shape for the credential and workflow routes. Its stable code lets a CLI
// distinguish an expired bearer from an unavailable grant without exposing the bearer itself.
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
	machine, authenticated, err := s.claimForGrant(r.Context(), req.SessionID, req.Secret, req.Tree, req.Issue)
	if err != nil {
		s.logRequestFailure(r, err, "api: list claims to mint grant")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	if !authenticated {
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_SESSION_SECRET", claim.InvalidSecret.Message)
		return
	}
	c := machine.Claim()
	if s.refuseIfStaleClaimFailure(w, r, c) {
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

func (s *server) claimForGrant(ctx context.Context, sessionID, secret, tree, issue string) (*supervise.Machine, bool, error) {
	current, found, err := s.supervisor.GrantClaim(ctx, issue, tree, sessionID)
	if err != nil || !found {
		return nil, false, err
	}
	m, _, ok := s.authenticated(current.Token, secret)
	return m, ok, nil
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
		machine, authenticated, err := s.claimForGrant(r.Context(), id.SessionID, id.Secret, id.Tree, id.Issue)
		if err != nil || !authenticated {
			return false
		}
		return s.refuseIfStaleClaimFailure(w, r, machine.Claim())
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
