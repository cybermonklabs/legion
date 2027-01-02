package github

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var browserPrincipalMissingRefusal = apicode.Refusal{Condition: apicode.BrowserPrincipalMissing, Code: apicode.BrowserSignInRequired}

const githubAccountUnlinked = dispatchgithub.Unlinked

type gitHubAccountStatus struct {
	State                string  `json:"state" enum:"connected,reconnect_required,unlinked"`
	GitHubUserID         *string `json:"github_user_id"`
	GitHubLogin          *string `json:"github_login"`
	ConnectionGeneration string  `json:"connection_generation"`
}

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
	connection := dispatchgithub.Connection{State: githubAccountUnlinked}
	if s.Deps.GitHubConnections != nil {
		if disconnect {
			var provider dispatchgithub.Provider
			if s.Deps.GitHubOAuth != nil {
				provider = s.Deps.GitHubOAuth
			}
			connection, err = s.Deps.GitHubConnections.Unlink(r.Context(), s.StoreOf(r.Context()).Pool, principal, provider,
				func(tx store.Tx, unlinked dispatchgithub.Connection) error {
					return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: gitHubAccountStatusOf(unlinked)})
				})
		} else {
			connection, err = s.Deps.GitHubConnections.AccountOn(r.Context(), s.StoreOf(r.Context()).Pool, principal)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, gitHubAccountStatusOf(connection))
}

func gitHubAccountStatusOf(connection dispatchgithub.Connection) gitHubAccountStatus {
	status := gitHubAccountStatus{
		State: connection.State, ConnectionGeneration: strconv.FormatInt(connection.ConnectionGeneration, 10),
	}
	if connection.State != githubAccountUnlinked {
		id := strconv.FormatInt(connection.GitHubUserID, 10)
		status.GitHubUserID, status.GitHubLogin = &id, &connection.Login
	}
	return status
}

func (s *Server) BrowserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.Deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = core.TimePrincipal(principals, r, person)
	return principal, verified, true, err
}
