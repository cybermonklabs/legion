package proxyrulestest

import (
	"net/http"
	"slices"
	"time"
)

// GitHubCall is the identity a request used, never its credential, headers or body. AppID and
// AppSlug name this stand's App only when the call was authenticated as it, through its JWT or
// one of its installation tokens. JWTIssuer records a signature-verified JWT's issuer even when
// it names another App and is refused. InstallationID and Account identify a minted token's
// installation. Status is the answer the stand wrote. These records are safe for test failures
// and proof artifacts; Service.Requests is the older, raw-wire recorder, not this accessor.
type GitHubCall struct {
	Method         string `json:"method"`
	Path           string `json:"path"`
	Status         int    `json:"status"`
	AppID          string `json:"app_id,omitempty"`
	AppSlug        string `json:"app_slug,omitempty"`
	JWTIssuer      string `json:"jwt_issuer,omitempty"`
	InstallationID int64  `json:"installation_id,omitempty"`
	Account        string `json:"account,omitempty"`
}

// Calls answers a copy in arrival order, without any token or private-key bytes.
func (g *GitHubStand) Calls() []GitHubCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// callIdentity also returns the App authentication verdict so a routed call verifies its RSA
// signature once, for both admission and the credential-free record.
func (g *GitHubStand) callIdentity(seen Request) (GitHubCall, bool) {
	call := GitHubCall{Method: seen.Method, Path: seen.Path}
	credential := githubCredential(seen)
	if issuer, duration, err := AppJWTClaims(g.options.AppKey, credential); err == nil && duration > 0 && duration <= 10*time.Minute {
		call.JWTIssuer = issuer
		if g.options.AppID == "" || issuer == g.options.AppID {
			call.AppID, call.AppSlug = issuer, g.options.AppSlug
			return call, true
		}
	} else if scope, minted := g.scopeOf(credential); minted {
		call.AppID, call.AppSlug = g.options.AppID, g.options.AppSlug
		call.Account, call.InstallationID = scope.owner, g.options.Installations[scope.owner]
	}
	return call, false
}

type githubResponse struct {
	http.ResponseWriter
	status int
}

func (w *githubResponse) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *githubResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}
