package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const runnerRequestToken = "runner-request-bearer"

type runnerAsked struct{ path, apiVersion, audience, authorization string }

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

func TestMachineIdentityGitHubActionsReadsTheRunnersEndpoint(t *testing.T) {
	t.Parallel()
	url, asked := stubRunner(t, func(n int, w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"count": 1, "value": "job.oidc.token." + strconv.Itoa(n)})
	})
	env := map[string]string{
		IdentityVar: IdentityGitHubActions, ActionsIDTokenRequestURLVar: url,
		ActionsIDTokenRequestTokenVar: runnerRequestToken, MachineAudienceVar: "example-audience",
	}
	getenv := func(name string) string { return env[name] }
	source, err := MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	source.(*GitHubActionsIdentity).HTTP.Transport = ownTransport(t)
	for _, want := range []string{"job.oidc.token.1", "job.oidc.token.2"} {
		token, tokenType, err := source.Token(context.Background())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if token != want || tokenType != oauthwire.SubjectTokenTypeGitHub {
			t.Errorf("Token = %q, %q, want %q, %q", token, tokenType, want, oauthwire.SubjectTokenTypeGitHub)
		}
	}
	wantAsked := runnerAsked{path: "/_apis/idtoken", apiVersion: "2.0", audience: "example-audience", authorization: "bearer " + runnerRequestToken}
	if got := asked(); len(got) != 2 || got[0] != wantAsked || got[1] != wantAsked {
		t.Errorf("the endpoint was asked %+v, want %+v twice: once at every read", got, wantAsked)
	}
	if describe := source.Describe(); !strings.Contains(describe, ActionsIDTokenRequestURLVar) || strings.Contains(describe, runnerRequestToken) {
		t.Errorf("Describe = %q, want it to name %s and not the bearer", describe, ActionsIDTokenRequestURLVar)
	}

	selector := IdentityVar + "=" + IdentityGitHubActions
	required := map[string]string{}
	for _, missing := range []string{ActionsIDTokenRequestTokenVar, MachineAudienceVar} {
		without := func(name string) string {
			if name == missing {
				return ""
			}
			return env[name]
		}
		source, err := MachineIdentity(without)
		if source != nil || err == nil || !strings.HasPrefix(err.Error(), missing+" ") || !strings.Contains(err.Error(), selector) || strings.ContainsAny(err.Error(), "\r\n") {
			t.Errorf("MachineIdentity without %s: %v, want a one-line refusal that begins with it and names %s", missing, err, selector)
			continue
		}
		required[missing] = err.Error()
	}
	if token, audience := required[ActionsIDTokenRequestTokenVar], required[MachineAudienceVar]; strings.ReplaceAll(token, ActionsIDTokenRequestTokenVar, MachineAudienceVar) != audience {
		t.Errorf("the refusal without %s is %q, and without %s %q; want the same refusal for each required setting", ActionsIDTokenRequestTokenVar, token, MachineAudienceVar, audience)
	}
	noEndpoint := func(name string) string {
		if name == IdentityVar {
			return IdentityGitHubActions
		}
		return ""
	}
	if source, err := MachineIdentity(noEndpoint); source != nil || err == nil || strings.ReplaceAll(err.Error(), ActionsIDTokenRequestURLVar, MachineAudienceVar) != required[MachineAudienceVar] {
		t.Errorf("MachineIdentity with no endpoint and no token file: %v, want the refusal of a required setting, for %s", err, ActionsIDTokenRequestURLVar)
	}

	refusing, _ := stubRunner(t, func(_ int, w http.ResponseWriter) {
		http.Error(w, "denied for "+runnerRequestToken, http.StatusForbidden)
	})
	env[ActionsIDTokenRequestURLVar] = refusing
	refused, err := MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	refused.(*GitHubActionsIdentity).HTTP.Transport = ownTransport(t)
	_, _, err = refused.Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), ActionsIDTokenRequestURLVar) || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), runnerRequestToken) {
		t.Errorf("Token from a refusing endpoint: %v, want an error naming %s and HTTP 403 and not the bearer", err, ActionsIDTokenRequestURLVar)
	}
}

func TestMachineIdentityGitHubActionsReadsATokenFile(t *testing.T) {
	t.Parallel()
	const marker = "fixture-workflow-file-marker"
	path := filepath.Join(t.TempDir(), marker)
	write := func(token string) {
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("first.run.token\n")
	source, err := MachineIdentity(func(name string) string {
		return map[string]string{IdentityVar: IdentityGitHubActions, MachineTokenFileVar: path}[name]
	})
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	for _, want := range []string{"first.run.token", "second.run.token"} {
		token, tokenType, err := source.Token(context.Background())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if token != want || tokenType != oauthwire.SubjectTokenTypeGitHub {
			t.Errorf("Token = %q, %q, want %q, %q", token, tokenType, want, oauthwire.SubjectTokenTypeGitHub)
		}
		write("second.run.token\n")
	}
	checkRefusal := func(stage string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), MachineTokenFileVar) || strings.Contains(err.Error(), marker) {
			t.Errorf("%s did not report a path-free error naming the setting", stage)
		}
		var pathErr *os.PathError
		if errors.As(err, &pathErr) && pathErr.Path != "" {
			t.Errorf("%s kept a configured path in the cause", stage)
		}
	}
	write("  \n")
	_, _, err = source.Token(context.Background())
	checkRefusal("empty token file", err)
	if err := os.Remove(path); err != nil {
		t.Fatal("remove the workflow token fixture")
	}
	_, _, err = source.Token(context.Background())
	checkRefusal("missing token file", err)
	if !errors.Is(err, os.ErrNotExist) {
		t.Error("the missing token file lost its error identity")
	}
}
