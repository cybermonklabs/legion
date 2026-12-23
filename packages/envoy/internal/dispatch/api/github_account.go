package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// browserPrincipalMissingRefusal is the refusal of a read of a person's linked GitHub account by
// a request that names no verified browser principal.
var browserPrincipalMissingRefusal = apicode.Refusal{Condition: apicode.BrowserPrincipalMissing, Code: apicode.BrowserSignInRequired}

// githubAccountUnlinked is the state of a principal's GitHub account that no link names.
const githubAccountUnlinked = store.GitHubUnlinked

// gitHubAccountStatus is the GET and DELETE answer of /api/v{1,2}/me/github-account:
// one body for both versions, the state of the link of the caller's verified
// browser principal, the linked account's numeric GitHub id as a decimal string and its login, both
// null while unlinked, and the connection generation, which an unlink, a relink and a revocation
// advance, "0" for a principal that never linked one. It carries no token.
type gitHubAccountStatus struct {
	State                string  `json:"state" enum:"connected,reconnect_required,unlinked"`
	GitHubUserID         *string `json:"github_user_id"`
	GitHubLogin          *string `json:"github_login"`
	ConnectionGeneration string  `json:"connection_generation"`
}

// getGitHubAccount answers GET /api/v1/me/github-account and GET /api/v2/me/github-account: the
// link of the caller's verified browser principal, which a verified sign-in or a verified
// Identity-Aware Proxy assertion names, and never an email, a header or a bearer token's owner. A
// request that proves no person is refused as every route refuses one (401 NO_IDENTITY). A
// credential that is no browser's (a personal or broker-issued token, the shared token, a
// service-account token, beside a cookie or not) and a person whose request carries no verified
// principal (a header identity, a session cookie no verified sign-in bound one to, or one whose
// binding a later sign-in replaced) are refused 403 BROWSER_SIGN_IN_REQUIRED, which tells the page
// to ask for a verified sign-in. A principal that linked no account is answered unlinked.
func (s *server) getGitHubAccount(w http.ResponseWriter, r *http.Request) {
	s.githubAccount(w, r, false)
}

// disconnectGitHubAccount ends only the caller's connection, and its link flows in progress, and
// then revokes at GitHub that connection's access token alone where the server has the GitHub
// OAuth client (store.GitHubConnections.Unlink), after the database commit; a revocation GitHub
// refuses is logged and changes nothing of the answer. The shared pool transaction joins the
// keyed-write commit mark: under an Idempotency-Key the caller was signed in before the key was
// claimed (keyedWrites), and the principal read writes nothing, so the disconnect is the one write
// the key marks. Cookie writes pass the router's same-origin guard.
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

// githubAccount reads, or with disconnect ends, the connection of the request's verified browser
// principal. The caller is the person at a browser the route's caller gate admitted (callerBrowser,
// admittedCaller), and the principal is what that browser's own credential verifies for that
// person (identity.PrincipalIdentity's Principal), which signs nobody in again. A deployment whose
// sign-in verifies no principal links no account to any browser.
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
