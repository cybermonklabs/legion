// packages/envoy/internal/cipherclient/github_actions_test.go

package cipherclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/github"
)

// runnerRequestToken is the bearer the stand-in runner endpoint takes, which no answer, error or
// description may carry.
const runnerRequestToken = "runner-request-bearer"

// runnerAsked is one request the stand-in runner endpoint was asked.
type runnerAsked struct{ path, apiVersion, audience, authorization string }

// stubRunner is the runner's OIDC token endpoint: each request is answered by answer, numbered
// from 1, and kept. Its URL carries a query, as the runner's own does.
func stubRunner(t *testing.T, answer func(n int, w http.ResponseWriter)) (string, func() []runnerAsked) {
	t.Helper()
	var mu sync.Mutex
	var asked []runnerAsked
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, runnerAsked{
			path: r.URL.Path, apiVersion: r.URL.Query().Get("api-version"),
			audience: r.URL.Query().Get("audience"), authorization: r.Header.Get("Authorization"),
		})
		n := len(asked)
		mu.Unlock()
		answer(n, w)
	}))
	t.Cleanup(server.Close)
	return server.URL + "/_apis/idtoken?api-version=2.0", func() []runnerAsked {
		mu.Lock()
		defer mu.Unlock()
		return append([]runnerAsked(nil), asked...)
	}
}

// TestMachineIdentityGitHubActionsReadsTheRunnersEndpoint: AGENT_SECRETS_MACHINE_IDENTITY
// github-actions asks the runner's endpoint, with the bearer the runner gave the job, for a token
// of AGENT_SECRETS_MACHINE_AUDIENCE at every read, and presents the answer as a workflow run's
// token. Each variable it needs is named when it is missing, and a refusal of the endpoint names
// the variable and never the bearer. Each identity asks on the client MachineIdentity built, its
// timeout kept, with a transport of the test's own.
func TestMachineIdentityGitHubActionsReadsTheRunnersEndpoint(t *testing.T) {
	t.Parallel()
	url, asked := stubRunner(t, func(n int, w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"count": 1, "value": "job.oidc.token." + strconv.Itoa(n)})
	})
	env := map[string]string{
		IdentityVar: "github-actions", github.ActionsIDTokenRequestURLVar: url,
		github.ActionsIDTokenRequestTokenVar: runnerRequestToken, "AGENT_SECRETS_MACHINE_AUDIENCE": "example-audience",
	}
	getenv := func(name string) string { return env[name] }
	source, err := MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	source.(*github.GitHubActionsIdentity).HTTP.Transport = ownTransport(t)
	for _, want := range []string{"job.oidc.token.1", "job.oidc.token.2"} {
		token, tokenType, err := source.Token(context.Background())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if token != want || tokenType != github.SubjectTokenType {
			t.Errorf("Token = %q, %q, want %q, %q", token, tokenType, want, github.SubjectTokenType)
		}
	}
	wantAsked := runnerAsked{path: "/_apis/idtoken", apiVersion: "2.0", audience: "example-audience", authorization: "bearer " + runnerRequestToken}
	if got := asked(); len(got) != 2 || got[0] != wantAsked || got[1] != wantAsked {
		t.Errorf("the endpoint was asked %+v, want %+v twice: once at every read", got, wantAsked)
	}
	if describe := source.Describe(); !strings.Contains(describe, github.ActionsIDTokenRequestURLVar) || strings.Contains(describe, runnerRequestToken) {
		t.Errorf("Describe = %q, want it to name %s and not the bearer", describe, github.ActionsIDTokenRequestURLVar)
	}

	for _, missing := range []string{github.ActionsIDTokenRequestTokenVar, "AGENT_SECRETS_MACHINE_AUDIENCE"} {
		without := func(name string) string {
			if name == missing {
				return ""
			}
			return env[name]
		}
		if _, err := MachineIdentity(without); err == nil || !strings.Contains(err.Error(), missing+" is required by "+IdentityVar+"=github-actions") {
			t.Errorf("MachineIdentity without %s: %v, want a refusal naming it", missing, err)
		}
	}
	noEndpoint := func(name string) string {
		if name == IdentityVar {
			return "github-actions"
		}
		return ""
	}
	if _, err := MachineIdentity(noEndpoint); err == nil || !strings.Contains(err.Error(), github.ActionsIDTokenRequestURLVar+" is required by "+IdentityVar+"=github-actions") {
		t.Errorf("MachineIdentity with no endpoint and no token file: %v, want a refusal naming %s", err, github.ActionsIDTokenRequestURLVar)
	}

	refusing, _ := stubRunner(t, func(_ int, w http.ResponseWriter) {
		http.Error(w, "denied for "+runnerRequestToken, http.StatusForbidden)
	})
	env[github.ActionsIDTokenRequestURLVar] = refusing
	refused, err := MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	refused.(*github.GitHubActionsIdentity).HTTP.Transport = ownTransport(t)
	_, _, err = refused.Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), github.ActionsIDTokenRequestURLVar) || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), runnerRequestToken) {
		t.Errorf("Token from a refusing endpoint: %v, want an error naming %s and HTTP 403 and not the bearer", err, github.ActionsIDTokenRequestURLVar)
	}
}

// TestMachineIdentityGitHubActionsFollowsNoRedirect: the request carries the runner's bearer. A
// redirect it followed would send that bearer on to a target on the runner's own origin, and take
// a token that another origin minted as the job's. So no request follows one: a 3xx is the
// endpoint's refusal, named by its status. Each identity asks on the client MachineIdentity built,
// its timeout kept, with a transport of the test's own.
func TestMachineIdentityGitHubActionsFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	elsewhere, elsewhereAsked := stubRunner(t, func(_ int, w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"value": "token-from-the-other-origin"})
	})
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, target := range []string{elsewhere, "/_apis/collect"} {
			label := strconv.Itoa(status) + " to " + target
			url, asked := stubRunner(t, func(n int, w http.ResponseWriter) {
				if n == 1 {
					w.Header().Set("Location", target)
					w.WriteHeader(status)
					_, _ = w.Write([]byte("Redirecting to " + target))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"value": "token-of-the-redirect"})
			})
			source, err := MachineIdentity(func(name string) string {
				return map[string]string{
					IdentityVar: "github-actions", github.ActionsIDTokenRequestURLVar: url,
					github.ActionsIDTokenRequestTokenVar: runnerRequestToken, "AGENT_SECRETS_MACHINE_AUDIENCE": "example-audience",
				}[name]
			})
			if err != nil {
				t.Fatalf("MachineIdentity: %v", err)
			}
			source.(*github.GitHubActionsIdentity).HTTP.Transport = ownTransport(t)
			token, _, err := source.Token(context.Background())
			want := "ask GitHub for this run's OIDC token at the URL " + github.ActionsIDTokenRequestURLVar + " names: the server answered HTTP " + strconv.Itoa(status)
			if err == nil || err.Error() != want {
				t.Errorf("%s: Token = %q, %v, want the refusal %q", label, token, err, want)
			}
			if got := asked(); len(got) != 1 {
				t.Errorf("%s: the runner's origin was asked %d times, want once: %+v", label, len(got), got)
			}
		}
	}
	if got := elsewhereAsked(); len(got) != 0 {
		t.Errorf("the other origin was asked %+v, want nothing", got)
	}
}

// TestMachineIdentityGitHubActionsReadsATokenFile: a job with no runner endpoint reads its run's
// token from AGENT_SECRETS_MACHINE_TOKEN_FILE at every read, as a workflow run's token, and an
// empty file is refused naming it.
func TestMachineIdentityGitHubActionsReadsATokenFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "run-token")
	write := func(token string) {
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("first.run.token\n")
	source, err := MachineIdentity(func(name string) string {
		return map[string]string{IdentityVar: "github-actions", "AGENT_SECRETS_MACHINE_TOKEN_FILE": path}[name]
	})
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	for _, want := range []string{"first.run.token", "second.run.token"} {
		token, tokenType, err := source.Token(context.Background())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if token != want || tokenType != github.SubjectTokenType {
			t.Errorf("Token = %q, %q, want %q, %q", token, tokenType, want, github.SubjectTokenType)
		}
		write("second.run.token\n")
	}
	write("  \n")
	if _, _, err := source.Token(context.Background()); err == nil {
		t.Error("Token accepted an empty file")
	} else {
		namesAll(t, "Token's error", err.Error(), "AGENT_SECRETS_MACHINE_TOKEN_FILE")
		if strings.Contains(err.Error(), path) {
			t.Error("Token's error printed the configured file path")
		}
	}
	description := source.Describe()
	namesAll(t, "Describe", description, "AGENT_SECRETS_MACHINE_TOKEN_FILE")
	if strings.Contains(description, path) {
		t.Error("Describe printed the configured file path")
	}
}
