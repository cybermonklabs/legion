package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// localHosts sends each named host to its test server and refuses all other hosts.
type localHosts struct {
	byHost map[string]*url.URL
	base   http.RoundTripper
}

func (h localHosts) RoundTrip(request *http.Request) (*http.Response, error) {
	local, served := h.byHost[request.URL.Host]
	if !served {
		return nil, fmt.Errorf("no local server stands in for %s: a test calls no service", request.URL.Host)
	}
	routed := request.Clone(request.Context())
	routed.URL.Scheme, routed.URL.Host = local.Scheme, local.Host
	return h.base.RoundTrip(routed)
}

// serveHostsLocally replaces the process-wide transport for the duration of this serial test.
func serveHostsLocally(t *testing.T, byHost map[string]string) {
	t.Helper()
	routes := make(map[string]*url.URL, len(byHost))
	for host, local := range byHost {
		parsed, err := url.Parse(local)
		if err != nil {
			t.Fatalf("parse the local server %q for %s: %v", local, host, err)
		}
		routes[host] = parsed
	}
	previous := http.DefaultTransport
	http.DefaultTransport = localHosts{byHost: routes, base: previous}
	t.Cleanup(func() { http.DefaultTransport = previous })
}

// The verifier comes from resolveBootConfig, loadEnvoyConfig and actionsTokenVerifier, as in
// configureRuntime, not a fixture's audience list. Both current origins write through the real
// route: the first token's write stores the run attempt's one row, and the second's, of the same
// run attempt and check run, answers that row and stores no other. Moving the served origin to the
// former list refuses the very same token and writes no row, while the canonical token still
// writes. The issuer and GitHub API are local stand-ins.
func TestDispatchActionsTokensUseOnlyCurrentOrigins(t *testing.T) {
	// Not parallel: serveHostsLocally replaces http.DefaultTransport for GitHub's discovery. Each
	// subtest's writes run under it, and Dispatch boots outside it, since the boot's envoy client
	// clones http.DefaultTransport as Go's own transport (envoy.Client.listenerTransport).
	const (
		canonical  = "https://from-envoy-json.example"
		served     = "https://served.example.test"
		former     = "https://former.example.test"
		proofOnly  = "https://proof.example.test"
		unlisted   = "https://unlisted.example.test"
		repository = "example-org/example-repo"
		commit     = "0123456789abcdef0123456789abcdef01234567"
		workflow   = ".github/workflows/ci.yaml"
		check      = "probe-passes"
	)
	issuer := oidctest.New(t)
	issuer.AdvertiseIssuer(oidc.GitHubActionsIssuer)
	signing := issuer.PublishKey(t, "github-actions-key")
	issuerURL, err := url.Parse(issuer.URL())
	if err != nil {
		t.Fatal(err)
	}
	githubIssuerURL, err := url.Parse(oidc.GitHubActionsIssuer)
	if err != nil {
		t.Fatal(err)
	}
	discoveryHostsLocal := func(t *testing.T) {
		serveHostsLocally(t, map[string]string{
			githubIssuerURL.Host: issuer.URL(),
			issuerURL.Host:       issuer.URL(),
		})
	}
	tokenFor := func(audience string) string {
		claims := issuer.Claims("repo:"+repository+":ref:refs/heads/main", audience)
		// AdvertiseIssuer changes discovery only; Claims still uses the stand-in's local URL.
		claims["iss"] = oidc.GitHubActionsIssuer
		claims["repository"], claims["event_name"], claims["ref"] = repository, "schedule", "refs/heads/main"
		claims["workflow_ref"] = repository + "/" + workflow + "@refs/heads/main"
		claims["job_workflow_ref"] = claims["workflow_ref"]
		claims["sha"], claims["workflow_sha"], claims["job_workflow_sha"] = commit, commit, commit
		claims["run_id"], claims["run_attempt"], claims["check_run_id"] = "73", "1", "97"
		claims["repository_id"], claims["repository_owner_id"] = "8801", "8802"
		claims["runner_environment"], claims["base_ref"], claims["head_ref"] = "github-hosted", "", ""
		return issuer.Mint(t, signing, claims)
	}
	canonicalToken, servedToken := tokenFor(canonical), tokenFor(served)
	serviceToken := tokenFor("dispatch-service")
	formerToken, proofToken, unlistedToken := tokenFor(former), tokenFor(proofOnly), tokenFor(unlisted)
	const spec = `---
type: requirement
id: the-probe-holds
kind: behavior
text:
  - The probe test passes on each commit.
---
type: check
id: probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestP
  job: go-checks
claim: The probe test passes.
procedure_text:
  - The program runs the probe test one time.
failing_example:
  - A probe test that fails.
`
	const workflowFile = "name: ci\non:\n  schedule:\n    - cron: '0 6 * * *'\njobs:\n  go-checks:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go test ./...\n"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/"+repository+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"token":"ghs_fake_77","expires_at":"2099-01-01T00:00:00Z"}`)
	})
	// The repository as GitHub answers any read of it, with the ids the project's row of
	// project_default_repo_ids holds (seeded with the project below) and each token carries.
	mux.HandleFunc("GET /repos/"+repository, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":8801,"owner":{"id":8802}}`, repository)
	})
	mux.HandleFunc("GET /repos/"+repository+"/check-runs/97", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":97,"name":"go-checks","head_sha":%q,"status":"in_progress"}`, commit)
	})
	mux.HandleFunc("GET /repos/"+repository+"/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != commit+":.dispatch/spec" {
			githubtest.Unexpected(t, w, r)
			return
		}
		fmt.Fprintf(w, `{"sha":"spec-tree","truncated":false,"tree":[{"path":"probe.yaml","mode":"100644","type":"blob","sha":"probe-blob","size":%d}]}`, len(spec))
	})
	mux.HandleFunc("GET /repos/"+repository+"/git/blobs/probe-blob", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(spec))})
	})
	mux.HandleFunc("GET /repos/"+repository+"/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("path") != workflow || r.URL.Query().Get("ref") != commit {
			githubtest.Unexpected(t, w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "path": workflow, "size": len(workflowFile), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(workflowFile))})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) })
	github := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pem := githubtest.Key(t)

	for _, source := range []string{"environment", "envoy.json", "envoy.json with trailing slash"} {
		t.Run(source, func(t *testing.T) {
			canonicalToken := canonicalToken
			home := envoyJSONHome(t)
			if source == "envoy.json with trailing slash" {
				// JSON accepts this canonical URL unchanged; its exact audience must still write.
				canonicalToken = tokenFor(canonical + "/")
				path := writeFile(t, filepath.Join(".config", "legion", "envoy.json"),
					`{"envoy":{"natsUrls":["nats://from-envoy-json:4222"]},"dispatch":{"serverUrl":"https://from-envoy-json.example/"}}`)
				home = filepath.Dir(filepath.Dir(filepath.Dir(path)))
			}
			database := storetest.Open(t)
			// The project and the ids of its default repository, as a person's set records them: the
			// fill that records them for a project with none runs at a process's boot, before this
			// project exists, and the route never reads them.
			if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', $1)`, repository); err != nil {
				t.Fatalf("seed the project's default repository: %v", err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into project_default_repo_ids (project, repo, repo_id, owner_id) values ('ACME', $1, 8801, 8802)`, repository); err != nil {
				t.Fatalf("seed the default repository's ids: %v", err)
			}
			start := func(retired bool) http.Handler {
				values := map[string]string{"DISPATCH_GITHUB_API_BASE": github, "DISPATCH_PROOF_ORIGINS": proofOnly}
				values["DISPATCH_OIDC_ISSUER"], values["DISPATCH_OIDC_AUDIENCE"] = issuer.URL(), "dispatch-service"
				if source == "environment" {
					values["DISPATCH_SERVER_URL"] = canonical
				}
				values["DISPATCH_SERVED_ORIGINS"], values["DISPATCH_FORMER_ORIGINS"] = served, former
				if retired {
					values["DISPATCH_SERVED_ORIGINS"], values["DISPATCH_FORMER_ORIGINS"] = "", served+","+former
				}
				env := bootEnvironment(values)
				boot, err := resolveBootConfig(env)
				if err != nil {
					t.Fatalf("resolve boot configuration: %v", err)
				}
				resolved, err := loadEnvoyConfig(env, config.LoadOptions{CWD: t.TempDir(), HomeDir: home})
				if err != nil {
					t.Fatalf("load envoy configuration: %v", err)
				}
				serverURL := resolved.Dispatch.ServerURL
				if err := checkAddresses(boot, serverURL); err != nil {
					t.Fatalf("validate the configured server addresses: %v", err)
				}
				verifier, err := actionsTokenVerifier(boot, serverURL)
				if err != nil {
					t.Fatalf("build the production Actions verifier: %v", err)
				}
				if verifier.Discovered() {
					t.Fatal("building the Actions verifier discovered GitHub at boot")
				}
				return routerFor(t, boot, routes.AppContextOptions{
					Store:         database,
					ServerURL:     serverURL,
					ActionsTokens: verifier,
					OIDC:          serviceTokenVerifier(boot),
					App:           &auth.AppConfig{ClientID: "Iv1.results-origins", PEM: pem},
				})
			}
			stored := 0
			post := func(t *testing.T, handler http.Handler, token, host string, wantStatus int) {
				t.Helper()
				body := fmt.Sprintf(`{"commit":%q,"check":%q,"verdict":"pass","observed":"the probe passed"}`, commit, check)
				request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/ACME/results", strings.NewReader(body))
				request.Host = host
				request.Header.Set("Authorization", "Bearer "+token)
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != wantStatus {
					t.Fatalf("result write under Host %s: status=%d body=%s, want %d", host, response.Code, response.Body.String(), wantStatus)
				}
				if wantStatus == http.StatusCreated || wantStatus == http.StatusOK {
					if wantStatus == http.StatusCreated {
						stored++
					}
					var result model.SpecCheckResult
					if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					p := result.Attestation.Predicate
					if result.ID == "" || p.Check != check || p.Verdict != "pass" || p.Job != "go-checks" || p.Run.Repository != repository || p.Run.CheckRunID != "97" {
						t.Fatalf("the route answered another result: %+v", result)
					}
				} else if !strings.Contains(response.Body.String(), "ACTIONS_TOKEN_AUDIENCE") {
					t.Fatalf("the refused audience answered another code: %s", response.Body.String())
				}
				var count int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from spec_check_results`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != stored {
					t.Fatalf("Postgres holds %d results after the write, want %d", count, stored)
				}
			}
			current := start(false)
			t.Run("canonical_and_served_origins_write", func(t *testing.T) {
				discoveryHostsLocal(t)
				post(t, current, canonicalToken, "another-host.example", http.StatusCreated)
				post(t, current, servedToken, "another-host.example", http.StatusOK)
			})
			t.Run("former_proof_only_and_unlisted_origins_refused_even_under_their_Host", func(t *testing.T) {
				discoveryHostsLocal(t)
				post(t, current, formerToken, "former.example.test", http.StatusUnauthorized)
				post(t, current, proofToken, "proof.example.test", http.StatusUnauthorized)
				post(t, current, unlistedToken, "unlisted.example.test", http.StatusUnauthorized)
			})
			t.Run("the_service_account_audience_refuses_an_Actions_token", func(t *testing.T) {
				discoveryHostsLocal(t)
				post(t, current, serviceToken, "another-host.example", http.StatusUnauthorized)
			})
			retired := start(true)
			t.Run("retired_served_origin_refuses_the_same_token", func(t *testing.T) {
				discoveryHostsLocal(t)
				post(t, retired, servedToken, "served.example.test", http.StatusUnauthorized)
				post(t, retired, canonicalToken, "another-host.example", http.StatusOK)
			})
		})
	}
}

func TestActionsTokenVerifierWithoutCurrentOrigins(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{"DISPATCH_FORMER_ORIGINS": "https://former.example.test"})
	verifier, err := actionsTokenVerifier(boot, "")
	if err != nil || verifier != nil {
		t.Fatalf("no canonical URL or served origin: verifier=%v err=%v, want neither", verifier, err)
	}
}

// The Actions verifier takes DISPATCH_TEST_OIDC_DISCOVERY_RETRY as the service-token verifier does
// (oidcDiscoveryRetry): once GitHub's discovery has failed, a token is judged again after that one
// wait, not after the five seconds a deployment spaces its discovery attempts by. The issuer is a
// local stand-in.
func TestActionsTokenVerifierTakesTheDiscoveryRetry(t *testing.T) {
	// Not parallel: serveHostsLocally replaces http.DefaultClient's transport for discovery.
	const audience = "https://dispatch.example.test"
	issuer := oidctest.New(t)
	issuer.AdvertiseIssuer(oidc.GitHubActionsIssuer)
	signing := issuer.PublishKey(t, "github-actions-key")
	issuerURL, err := url.Parse(issuer.URL())
	if err != nil {
		t.Fatal(err)
	}
	githubIssuerURL, err := url.Parse(oidc.GitHubActionsIssuer)
	if err != nil {
		t.Fatal(err)
	}
	serveHostsLocally(t, map[string]string{
		githubIssuerURL.Host: issuer.URL(),
		issuerURL.Host:       issuer.URL(),
	})
	claims := issuer.Claims("repo:example-org/example-repo:ref:refs/heads/main", audience)
	claims["iss"] = oidc.GitHubActionsIssuer
	token := issuer.Mint(t, signing, claims)
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_OIDC_DISCOVERY_RETRY": "10ms"})
	verifier, err := actionsTokenVerifier(boot, audience)
	if err != nil {
		t.Fatalf("build the production Actions verifier: %v", err)
	}
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	if _, err := verifier.Verify(t.Context(), token); !errors.Is(err, oidc.ErrIssuerUnavailable) {
		t.Fatalf("a token while GitHub's discovery fails: %v, want ErrIssuerUnavailable", err)
	}
	issuer.FailDiscovery(0)
	restored := time.Now()
	err = testwait.Until(t, "the verifier to answer a token once GitHub's discovery answers again", func() (error, bool) {
		_, err := verifier.Verify(t.Context(), token)
		return err, !errors.Is(err, oidc.ErrIssuerUnavailable)
	})
	if err != nil {
		t.Fatalf("a token once GitHub's discovery answers again: %v, want it verified", err)
	}
	// Two seconds is far past the 10ms wait and short of a deployment's five-second spacing.
	if took := time.Since(restored); took > 2*time.Second {
		t.Fatalf("GitHub's discovery answers again, and the verifier took a token only %s later: it keeps a deployment's spacing, not DISPATCH_TEST_OIDC_DISCOVERY_RETRY's 10ms", took)
	}
}
