package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// GrantRequest asks for a grant of a claim (all four fields), of the controller's registered session
// (SessionID and Secret), of the controller by the secret that it was started with (Secret alone), or of
// the operator, whose bearer is in the header (none).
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
	case req.SessionID == "" && req.Secret != "":
		s.controllerStartGrant(w, r, req.Secret)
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
	grant, ok := s.mintFor(w, r, machine, c)
	if !ok {
		return
	}
	s.writeAnswer(w, r, AnswerGrant, http.StatusOK, GrantResponse{GrantID: grant.ID, ExpiresAt: grant.ExpiresAt.UTC().Format(timeFormat)})
}

func (s *server) mintFor(w http.ResponseWriter, r *http.Request, machine *supervise.Machine, c supervise.Claim) (credential.Grant, bool) {
	if s.refuseIfStaleClaimFailure(w, r, c) {
		return credential.Grant{}, false
	}
	now := machine.Claim()
	if now.Generation != c.Generation {
		s.refuseStaleGeneration(w, r, "grant", BootToken{Claim: c.Token, Generation: c.Generation}, now.Generation)
		return credential.Grant{}, false
	}
	if s.refuseIfStaleClaimFailure(w, r, now) {
		return credential.Grant{}, false
	}
	c, ended, err := s.workEnded(r.Context(), c)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the claim's issue and tree root to mint grant")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return credential.Grant{}, false
	}
	if ended != "" {
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_SESSION_SECRET", ended)
		return credential.Grant{}, false
	}
	grant, err := s.grants.Mint(c)
	if err != nil {
		s.log.Error("api: mint claim grant", "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return credential.Grant{}, false
	}
	return grant, true
}

// workEnded names why a tree root's or member's claim may no longer work, or "" when it may. Its
// issue has left the workflow, or its tree's root closed done and lingers. Dispatch's verified close
// can pass while a child's done has not reached the record, so the child's old run is still live at
// the root's close; the root's leave queues the end_session of each claim of the root and of each
// member, and until that row runs the old run could otherwise mint a grant. The answer is the one
// that claim gets once its session ends. The claims the linger keeps are spared as workflow's
// beginLinger spares them (record.LingerRetroAgents, record.LingerCheckWorkers): the agent of an
// open retro of the tree at the issue, and the worker of an open production check of the issue
// that can run in it, unless a stop holds the issue: a stop keeps no check's worker, since
// workflow's stopMembers spares only retros and a holding leave spares no checking worker. A retro
// that is a task in Dispatch goes on after its issue's close too (record.Store.ServesRetroTask). A
// worker on an open task of its issue works in the tree that the issue is in, also while its claim
// still names the tree the issue left (record.Store.ServesTask): the claim answered names that tree,
// and the grant is minted from it. The
// root's architect is left to its own fence, the retro wake (workflow.retroWake,
// endArchitectAfterRetros), which starts it again while the tree takes a retro's wake, and a root
// that left the workflow while the operator holds its tree ends no claim (workflow's
// leaveUnderOperator leaves the operator's tree alone).
func (s *server) workEnded(ctx context.Context, c supervise.Claim) (supervise.Claim, string, error) {
	if s.pool == nil || s.records == nil {
		return c, "", nil
	}
	var ended string
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if c, err = claimInIssueTree(ctx, s.records, tx, c); err != nil {
			return err
		}
		ended, err = claimWorkEnded(ctx, s.records, tx, c)
		return err
	})
	return c, ended, err
}

func claimInIssueTree(ctx context.Context, records record.Store, tx pgx.Tx, c supervise.Claim) (supervise.Claim, error) {
	if c.Issue == "" {
		return c, nil
	}
	issue, err := records.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil || issue.Tree == c.Tree {
		return c, err
	}
	serves, err := records.ServesTask(ctx, tx, c.Issue, c.Token)
	if serves {
		c.Tree = issue.Tree
	}
	return c, err
}

func claimWorkEnded(ctx context.Context, records record.Store, tx pgx.Tx, c supervise.Claim) (string, error) {
	rooted := c.Issue == c.Tree
	if c.Issue == "" || rooted && c.Role == claim.RoleArchitect {
		return "", nil
	}
	issue, err := records.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return "", err
	}
	root := issue
	if !rooted {
		if root, err = records.Issue(ctx, tx, c.Tree); err != nil {
			return "", err
		}
	}
	end, err := record.WorkEnded(ctx, records, tx, *issue, root)
	if err != nil {
		return "", err
	}
	var ended string
	switch end {
	case record.WorkEndLeft:
		ended = fmt.Sprintf("%s has left the workflow (phase %s, status %s), so the work of %s ended and no grant is minted for it",
			c.Issue, issue.Phase, issue.Status, c.Token)
	case record.WorkEndRootDone:
		ended = fmt.Sprintf("the root %s of %s closed done, so the work of %s ended and no grant is minted for it", c.Tree, c.Issue, c.Token)
	case record.WorkEndRootStopped:
		ended = fmt.Sprintf("the stop of the root %s left the tree of %s, so the work of %s ended and no grant is minted for it", c.Tree, c.Issue, c.Token)
	default:
		return "", nil
	}
	spared, err := lingerKeeps(ctx, records, tx, *issue, !rooted && root != nil && record.LingerHolds(*root), c.Token)
	if err != nil || spared {
		return "", err
	}
	return ended, nil
}

func lingerKeeps(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, held bool, token claim.Token) (bool, error) {
	retros, err := records.OpenRetrosOfTree(ctx, tx, issue.Tree)
	if err != nil {
		return false, err
	}
	if slices.Contains(record.LingerRetroAgents(retros)[issue.Key], token) {
		return true, nil
	}
	if issue.StoppedBy != "" {
		return false, nil
	}
	if issue.Closed() {
		if serves, err := records.ServesRetroTask(ctx, tx, issue.Key, token); err != nil || serves {
			return serves, err
		}
	}
	workers, err := record.LingerCheckWorkers(ctx, records, tx, issue, held)
	return err == nil && slices.Contains(workers, token), err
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
		if s.controllerLaunched && !grant.Operator {
			stored, found, err := s.controller.Controller(r.Context(), s.project)
			if err != nil || !found || !stored.Registered() || stored.Generation != grant.ControllerGeneration() ||
				string(stored.Session) != grant.Session || !s.servingController(stored) {
				s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
				return credential.Grant{}, false
			}
		}
		return grant, true
	}
	held, holds := s.claimHolds(grant)
	if !holds {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return credential.Grant{}, false
	}
	if s.refuseIfStaleClaimFailure(w, r, held) {
		return credential.Grant{}, false
	}
	noteRequester(r.Context(), grant.Claim)
	return grant, true
}

const grantRevoked = "grant no longer belongs to an authenticated claim"

func (s *server) claimHolds(grant credential.Grant) (supervise.Claim, bool) {
	machine, supervised := s.supervisor.Machine(grant.Claim)
	if !supervised {
		return supervise.Claim{}, false
	}
	held := machine.Claim()
	return held, s.grants.StillMatches(grant, held)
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
	held, holds := s.claimHolds(grant)
	if !holds {
		return false
	}
	return s.refuseIfStaleClaimFailure(w, r, held)
}

func (s *server) operatorAuthorized(r *http.Request) bool {
	given, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return s.operatorSet && bearer && secureBearerEqual(s.operatorHash, given)
}
