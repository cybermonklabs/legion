package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

func TestPolicyGateRepositorySamplingUsesMetadataAndRevokes(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNoContent, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			testPolicyGateRepositoryRevocation(t, status)
		})
		t.Run("command/"+http.StatusText(status), func(t *testing.T) {
			f := policyGateFixture(t)
			profiles := `{"generation":1,"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}]}`
			if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(profiles), 0o600); err != nil {
				t.Fatal(err)
			}
			app, _, _ := policyGateGitHubStand(t, status)
			f.env["BROKER_AIRLOCK_TEST_GITHUB_API_BASE"] = app.Base
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("broker tried to reach %s outside the GitHub stand", r.Host)
				w.WriteHeader(http.StatusBadGateway)
			}))
			defer proxy.Close()
			f.env["HTTPS_PROXY"] = proxy.URL
			f.record(t)
			wantCode, wantRevoked := 0, 1
			if status == http.StatusInternalServerError {
				wantCode, wantRevoked = 1, 0
			}
			reportFile := filepath.Join(t.TempDir(), "report.json")
			env := make([]string, 0, len(f.env))
			for key, value := range f.env {
				env = append(env, key+"="+value)
			}
			code, summary, stderr := runBinary(t, buildBroker(t), env, "policy", "gate", "github-apps", "--report", reportFile)
			if code != wantCode {
				t.Fatalf("exit %d, want %d; stdout %s; stderr %s", code, wantCode, summary, stderr)
			}
			var report policygate.Report
			raw, err := os.ReadFile(reportFile)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if report.Tokens.Minted != 1 || report.Tokens.Revoked != wantRevoked || !strings.Contains(summary, fmt.Sprintf(`"minted":1,"revoked":%d`, wantRevoked)) {
				t.Fatalf("report tokens %+v, summary %s", report.Tokens, summary)
			}
			if wantCode == 1 && (len(report.Tokens.Failures) != 1 || !strings.Contains(report.Tokens.Failures[0], "installation 42")) {
				t.Errorf("report did not name the failed installation: %+v", report.Tokens)
			}
		})
	}
}

func TestPolicyGateRepositorySamplingHandlesSmallInstallationsAndFailures(t *testing.T) {
	t.Parallel()
	for _, failMint := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail-mint=%t", failMint), func(t *testing.T) {
			f := policyGateFixture(t)
			profiles := `{"generation":1,"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}]}`
			if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(profiles), 0o600); err != nil {
				t.Fatal(err)
			}
			app, listed, revoked := policyGateGitHubSamplingStand(t, http.StatusNoContent, true, failMint)
			f.env["BROKER_AIRLOCK_TEST_GITHUB_API_BASE"] = app.Base
			f.record(t)
			if failMint {
				line := f.run(t, 3)
				if !strings.Contains(line, "GitHub installation repositories for WIDGETS_APP on acme:") || !strings.Contains(line, "500") || listed.Load() != 0 {
					t.Fatalf("mint failure did not name its cause without sampling: %s", line)
				}
				return
			}
			line := f.run(t, 0)
			if !strings.Contains(line, `"GitHub installation repositories":1`) || listed.Load() != 1 || revoked.Load() != 1 {
				t.Fatalf("one-repository installation was not sampled and revoked once: %s", line)
			}
		})
	}
}

// A token request whose reply is lost may have left GitHub holding a token that nobody received. The
// gate must not ask again, since a second token would hide the first, and it must not pass, on a
// database with no records either. It counts that request as uncertain, and one GitHub refused as
// neither granted nor uncertain. The stand here would grant the second request: the case that loses
// nothing shows it.
func TestPolicyGateAsksOnceForATokenWhoseReplyIsLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		lose, refuse      bool
		code              int
		listings, revoked int32
		tokens, sampling  string
	}{
		{
			name: "lost", lose: true, code: 3, tokens: `"tokens":{"attempted":1,"minted":0,"revoked":0,"uncertain":1}`,
			sampling: `"sampling":{"asked":1,"held":0,"read":0,"repositories":0}`,
		},
		{
			name: "refused", refuse: true, code: 3, tokens: `"tokens":{"attempted":1,"minted":0,"revoked":0,"uncertain":0}`,
			sampling: `"sampling":{"asked":1,"held":0,"read":0,"repositories":0}`,
		},
		{
			name: "granted", code: 0, listings: 1, revoked: 1, tokens: `"tokens":{"attempted":1,"minted":1,"revoked":1,"uncertain":0}`,
			sampling: `"sampling":{"asked":1,"held":2,"read":1,"repositories":2}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := policyGateFixture(t)
			profiles := `{"generation":1,"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}]}`
			if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(profiles), 0o600); err != nil {
				t.Fatal(err)
			}
			app, listed, revoked := policyGateGitHubStand(t, http.StatusNoContent)
			stand, err := url.Parse(app.Base)
			if err != nil {
				t.Fatal(err)
			}
			var created atomic.Int32
			answer := httputil.NewSingleHostReverseProxy(stand)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/access_tokens") && created.Add(1) == 1 && (tc.lose || tc.refuse) {
					_, _ = io.Copy(io.Discard, r.Body)
					if tc.refuse {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					// The request arrived whole, and the connection ends before any answer.
					panic(http.ErrAbortHandler)
				}
				answer.ServeHTTP(w, r)
			}))
			defer front.Close()
			f.env["BROKER_AIRLOCK_TEST_GITHUB_API_BASE"] = front.URL
			line := f.run(t, tc.code)
			if created.Load() != 1 || listed.Load() != tc.listings || revoked.Load() != tc.revoked {
				t.Errorf("%d token requests, %d listings, %d revocations; want 1, %d and %d", created.Load(), listed.Load(), revoked.Load(), tc.listings, tc.revoked)
			}
			if !strings.Contains(line, tc.tokens) || !strings.Contains(line, tc.sampling) || strings.Contains(line, "GitHub installation repositories for WIDGETS_APP on acme:") != (tc.code == 3) {
				t.Errorf("summary %s, want %s and %s, and the unread listing named only when no token came back", line, tc.tokens, tc.sampling)
			}
		})
	}
}

func policyGateGitHubStand(t *testing.T, revokeStatus int) (secrets.GitHubApp, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	return policyGateGitHubSamplingStand(t, revokeStatus, false, false)
}

func policyGateGitHubSamplingStand(t *testing.T, revokeStatus int, singleRepo, failMint bool) (secrets.GitHubApp, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var listed, revoked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app/installations":
			fmt.Fprint(w, `[{"id":42,"account":{"login":"Acme"},"permissions":{"metadata":"read","contents":"write"}}]`)
		case "POST /app/installations/42/access_tokens":
			if failMint {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var scope struct{ Permissions map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.Permissions) != 1 || scope.Permissions["metadata"] != "read" {
				t.Errorf("installation credential scope = %v (%v)", scope.Permissions, err)
				http.Error(w, "unexpected token scope", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"fixture-installation","permissions":{"metadata":"read"},"expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET /installation/repositories":
			if r.Header.Get("Authorization") != "Bearer fixture-installation" || r.URL.Query().Get("per_page") != "2" {
				t.Errorf("repository sample request = %s", r.URL)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listed.Add(1)
			if singleRepo {
				fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"Acme/Widgets"}]}`)
			} else {
				fmt.Fprint(w, `{"total_count":2,"repositories":[{"full_name":"Acme/Widgets"},{"full_name":"Acme/Tools"}]}`)
			}
		case "DELETE /installation/token":
			if r.Header.Get("Authorization") == "Bearer fixture-installation" {
				revoked.Add(1)
			}
			w.WriteHeader(revokeStatus)
		default:
			t.Errorf("unexpected GitHub route: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return secrets.GitHubApp{Base: srv.URL, HTTP: srv.Client()}, &listed, &revoked
}

func testPolicyGateRepositoryRevocation(t *testing.T, revokeStatus int) {
	t.Helper()
	app, listed, revoked := policyGateGitHubStand(t, revokeStatus)
	source := policy.Secret{Name: "WIDGETS_APP", Source: policy.TypeSource(policy.TypeGitHubApp, "fixture")}
	var tokens policygate.Tokens
	var sampling policygate.Sampling
	read := gateRepositoryReader(app, map[string]policy.Secret{source.Name: source},
		map[string]string{source.Name: policytest.TypeValue(policy.TypeGitHubApp)}, &tokens, &sampling)
	for range 2 {
		got, err := read(t.Context(), source.Name, "acme")
		if err != nil || got.Total != 2 || !slices.Equal(got.Names, []string{"acme/widgets", "acme/tools"}) {
			t.Fatalf("repository sample = %v, %v", got, err)
		}
	}
	if listed.Load() != 1 || revoked.Load() != 1 {
		t.Fatalf("listing count %d, revocation count %d; want one of each", listed.Load(), revoked.Load())
	}
	if want := (policygate.Sampling{Asked: 1, Read: 1, Repositories: 2, Held: 2}); sampling != want {
		t.Errorf("sampling %+v, want %+v: the second read asks GitHub nothing", sampling, want)
	}
	report := policygate.Report{Tokens: tokens}
	wantRevoked, wantCode := 1, 0
	if revokeStatus != http.StatusNoContent {
		wantRevoked, wantCode = 0, 1
		if len(tokens.Failures) != 1 || !strings.Contains(tokens.Failures[0], "42") || !strings.Contains(tokens.Failures[0], "WIDGETS_APP") {
			t.Errorf("failed installation not identified: %v", tokens.Failures)
		}
	}
	if tokens.Attempted != 1 || tokens.Uncertain != 0 || tokens.Minted != 1 || tokens.Revoked != wantRevoked || report.ExitCode() != wantCode {
		t.Errorf("tokens %+v, exit %d; want 1 attempted, 1 minted, none uncertain, %d revoked and exit %d", tokens, report.ExitCode(), wantRevoked, wantCode)
	}
	line, err := report.Summary()
	if err != nil || !bytes.Contains(line, []byte(fmt.Sprintf(`"minted":1,"revoked":%d`, wantRevoked))) {
		t.Errorf("summary %s, %v; want both token counts", line, err)
	}
}
