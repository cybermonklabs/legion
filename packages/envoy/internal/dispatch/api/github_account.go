package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var browserPrincipalMissingRefusal = apicode.Refusal{Condition: apicode.BrowserPrincipalMissing, Code: apicode.BrowserSignInRequired}

const githubAccountUnlinked = store.GitHubUnlinked

type gitHubAccountStatus struct {
	State                string  `json:"state" enum:"connected,reconnect_required,unlinked"`
	GitHubUserID         *string `json:"github_user_id"`
	GitHubLogin          *string `json:"github_login"`
	ConnectionGeneration string  `json:"connection_generation"`
}

func (s *server) getGitHubAccount(w http.ResponseWriter, r *http.Request) {
	s.githubAccount(w, r, false)
}

func (s *server) disconnectGitHubAccount(w http.ResponseWriter, r *http.Request) {
	s.githubAccount(w, r, true)
}

// browserPrincipal is the verified principal that r's own browser credential names for person
// (identity.PrincipalIdentity's Principal), read without signing the person in again: the one read
// of the identity resolver behind the caller gate, for a value the admitted caller does not carry.
// served is false on a deployment whose sign-in verifies no principal.
func (s *server) browserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = principals.Principal(r, person)
	return principal, verified, true, err
}

func (s *server) githubAccount(w http.ResponseWriter, r *http.Request, disconnect bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	principal, verified, served, err := s.browserPrincipal(r, caller.ID)
	if !served {
		writeError(w, r, apicode.BrowserSignInRequired,
			"a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in")
		return
	}
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !verified {
		writeError(w, r, apicode.BrowserSignInRequired,
			"this browser's sign-in names no verified account: sign in again to link or read a GitHub account")
		return
	}
	status := gitHubAccountStatus{State: githubAccountUnlinked, ConnectionGeneration: "0"}
	if s.deps.GitHubConnections != nil {
		var connection store.GitHubConnection
		if disconnect {
			var provider store.GitHubProvider
			if s.deps.GitHubOAuth != nil {
				provider = s.deps.GitHubOAuth
			}
			connection, err = s.deps.GitHubConnections.Unlink(r.Context(), principal, provider)
		} else {
			connection, err = s.deps.GitHubConnections.Get(r.Context(), principal)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		status.State = connection.State
		status.ConnectionGeneration = strconv.FormatInt(connection.ConnectionGeneration, 10)
		if connection.State != githubAccountUnlinked {
			id := strconv.FormatInt(connection.GitHubUserID, 10)
			status.GitHubUserID, status.GitHubLogin = &id, &connection.Login
		}
	}
	WriteJSON(w, http.StatusOK, status)
}
