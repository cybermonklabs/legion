package github

import (
	"net/http"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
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
	status := gitHubAccountStatus{State: githubAccountUnlinked, ConnectionGeneration: "0"}
	if s.Deps.GitHubConnections != nil {
		var connection dispatchgithub.Connection
		if disconnect {
			var provider dispatchgithub.Provider
			if s.Deps.GitHubOAuth != nil {
				provider = s.Deps.GitHubOAuth
			}
			connection, err = s.Deps.GitHubConnections.Unlink(r.Context(), principal, provider)
		} else {
			connection, err = s.Deps.GitHubConnections.Account(r.Context(), principal)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		status.State = connection.State
		status.ConnectionGeneration = strconv.FormatInt(connection.ConnectionGeneration, 10)
		if connection.State != githubAccountUnlinked {
			id := strconv.FormatInt(connection.GitHubUserID, 10)
			status.GitHubUserID, status.GitHubLogin = &id, &connection.Login
		}
	}
	routing.WriteJSON(w, http.StatusOK, status)
}

func (s *Server) BrowserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.Deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = core.TimePrincipal(principals, r, person)
	return principal, verified, true, err
}
