package github

import (
	"context"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/dispatchops/me"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var browserPrincipalMissingRefusal = apicode.Refusal{Condition: apicode.BrowserPrincipalMissing, Code: apicode.BrowserSignInRequired}

const githubAccountUnlinked = dispatchgithub.Unlinked

type gitHubAccountStatus = me.GitHubAccountStatus

func (s *Server) getGitHubAccount(w http.ResponseWriter, r *http.Request) {
	s.githubAccount(w, r, false)
}

func (s *Server) disconnectGitHubAccount(w http.ResponseWriter, r *http.Request) {
	s.githubAccount(w, r, true)
}

func (s *Server) githubAccount(w http.ResponseWriter, r *http.Request, disconnect bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	principal, verified, served, err := s.BrowserPrincipal(r, caller.ID)
	if !served {
		core.WriteError(w, r, apicode.BrowserSignInRequired,
			"a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in")
		return
	}
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if !verified {
		core.WriteError(w, r, apicode.BrowserSignInRequired,
			"this browser's sign-in names no verified account: sign in again to link or read a GitHub account")
		return
	}
	status, err := s.accountOf(r.Context(), principal, disconnect)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, status)
}

// AccountOf is the GitHub account linked to the verified principal of person's browser, whose link it ends
// first where end says so. verified is false for a request that names no such principal.
func AccountOf(ctx context.Context, server *core.Server, callers routing.Callers, person string, end bool) (status me.GitHubAccountStatus, verified bool, err error) {
	principal, verified, _, err := callers.Principal(person)
	if err != nil || !verified {
		return me.GitHubAccountStatus{}, false, err
	}
	status, err = Of(server).accountOf(ctx, principal.(auth.Principal), end)
	return status, true, err
}

func (s *Server) accountOf(ctx context.Context, principal auth.Principal, end bool) (me.GitHubAccountStatus, error) {
	status := me.GitHubAccountStatus{State: githubAccountUnlinked, ConnectionGeneration: "0"}
	if s.Deps.GitHubConnections == nil {
		return status, nil
	}
	var connection dispatchgithub.Connection
	var err error
	if end {
		var provider dispatchgithub.Provider
		if s.Deps.GitHubOAuth != nil {
			provider = s.Deps.GitHubOAuth
		}
		connection, err = s.Deps.GitHubConnections.Unlink(ctx, principal, provider)
	} else {
		connection, err = s.Deps.GitHubConnections.AccountOn(ctx, s.StoreOf(ctx).Pool, principal)
	}
	if err != nil {
		return me.GitHubAccountStatus{}, err
	}
	status.State = connection.State
	status.ConnectionGeneration = strconv.FormatInt(connection.ConnectionGeneration, 10)
	if connection.State != githubAccountUnlinked {
		id := strconv.FormatInt(connection.GitHubUserID, 10)
		status.GitHubUserID, status.GitHubLogin = &id, &connection.Login
	}
	return status, nil
}

func (s *Server) BrowserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.Deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = core.TimePrincipal(principals, r, person)
	return principal, verified, true, err
}
