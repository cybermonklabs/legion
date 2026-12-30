package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const (
	comparisonTestProfile  = "EXAMPLE_GITHUB_READ"
	comparisonTestService  = "example-results"
	comparisonTestRepo     = "example/widgets"
	comparisonTestTarget   = "https://github.com/example/widgets"
	comparisonTestSHA      = "1234567890123456789012345678901234567890"
	comparisonTestToken    = "test-installation-token"
	comparisonRotatedToken = "test-rotated-installation-token"
	comparisonGrantID      = "10000000-0000-4000-8000-000000000001"
	comparisonNextGrantID  = "10000000-0000-4000-8000-000000000002"
)

func TestGitHubComparisonReaderUsesOnlyTheConfiguredBrokerGrant(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, refusal string
		brokerCalls   int32
		outage        bool
		wrongIdentity bool
		foreignRepo   bool
		deny          bool
		stalePolicy   bool
		partial       bool
		wrongTarget   bool
		wrongAccount  bool
		expired       bool
		rotate        bool
		scheduler     bool
	}{
		{name: "wrong pod token", wrongIdentity: true, refusal: "ACCOUNT_NOT_LISTED", brokerCalls: 1},
		{name: "other repository", foreignRepo: true, refusal: "repository"},
		{name: "broker denied", deny: true, refusal: "denied", brokerCalls: 3},
		{name: "stale policy release hits the foreground deadline", stalePolicy: true, refusal: "POLICY_STALE", brokerCalls: 4},
		{name: "permissions left out", partial: true, refusal: "permissions", brokerCalls: 4},
		{name: "wrong release target", wrongTarget: true, refusal: "target", brokerCalls: 4},
		{name: "wrong installation account", wrongAccount: true, refusal: "target account", brokerCalls: 4},
		{name: "expired installation", expired: true, refusal: "expiry", brokerCalls: 4},
		{name: "broker unavailable", outage: true, refusal: "log in the pod"},
		{name: "configured pod and exact target"},
		{name: "refresh renews with the current projected token", rotate: true},
		{name: "scheduler reads a private branch", scheduler: true},
		{name: "scheduler refuses a denied private grant", scheduler: true, deny: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var brokerCalls, releases, gitHubCalls atomic.Int32
			podToken := comparisonPodToken("example-reader")
			rotatedPodToken := comparisonPodTokenWithSignature("example-reader", "rotated fixture signature")
			profile, service := comparisonTestProfile, comparisonTestService
			if row.scheduler {
				profile, service = "EXAMPLE_SCHEDULER_GITHUB_READ", "codegraph-bases"
				podToken = comparisonPodToken("example-scheduler")
			}
			var proofs sync.Mutex
			var launcherKey, sessionKey string
			seenProofs := map[string]bool{}
			verifier := ciphertest.ProofVerifier{
				Skew: time.Minute,
				LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
					return launcherKey, id == "launcher-1" && launcherKey != "", nil
				},
				Lookup: func(_ context.Context, id string) (ciphertest.ProofEnrollment, bool, error) {
					return ciphertest.ProofEnrollment{Thumbprint: sessionKey}, id == "enrollment-1" && sessionKey != "", nil
				},
				Replay: func(_ context.Context, jti string, _ time.Time) (bool, error) {
					fresh := !seenProofs[jti]
					seenProofs[jti] = true
					return fresh, nil
				},
			}
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				brokerCalls.Add(1)
				if r.Method != http.MethodPost {
					t.Errorf("unexpected broker method %s", r.Method)
					http.NotFound(w, r)
					return
				}
				proofs.Lock()
				defer proofs.Unlock()
				if r.URL.Path != "/v1/launcher-credentials/token" {
					subject, err := verifier.Verify(r.Context(), r.Header.Get("Proof"), r.Method, "http://"+r.Host+r.URL.Path, time.Now())
					if err != nil || (subject.LauncherID != "") != (r.URL.Path == "/v1/enrollments") {
						t.Errorf("%s did not prove the expected launcher or enrollment: %v", r.URL.Path, err)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
				}
				switch r.URL.Path {
				case "/v1/launcher-credentials/token":
					body := readComparisonBrokerBody(t, r)
					if body["token"] != podToken {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":"ACCOUNT_NOT_LISTED","error":"wrong projected account"}`)
						return
					}
					object, err := ciphertest.VerifyRequestObject(body["request"], "http://"+r.Host, time.Minute, time.Now())
					if err != nil || object.Service() != service || len(object.Details) != 1 || object.Details[0].Identifier != "pod-uid" {
						t.Errorf("login did not sign the configured service and pod UID: %v", err)
					}
					launcherKey = object.Thumbprint
					fmt.Fprint(w, `{"credential_id":"launcher-1"}`)
				case "/v1/enrollments":
					body := readComparisonBrokerBody(t, r)
					if body["kind"] != "pod" || body["runtime_id"] != "pod-uid" || body["pod_token"] != podToken || body["thumbprint"] == "" {
						t.Error("enrollment did not prove the configured pod and its session key")
					}
					sessionKey = body["thumbprint"]
					lease := time.Now().Add(time.Hour)
					if row.rotate {
						lease = time.Now()
					}
					writeComparisonBrokerAnswer(t, w, map[string]any{"enrollment_id": "enrollment-1", "lease_expires_at": lease})
				case "/v1/enrollments/enrollment-1/renew":
					body := readComparisonBrokerBody(t, r)
					if !row.rotate || body["pod_token"] != rotatedPodToken {
						t.Error("renewal did not prove the pod with the rotated token")
					}
					writeComparisonBrokerAnswer(t, w, map[string]any{"lease_expires_at": time.Now().Add(time.Hour)})
				case "/v1/requests":
					body := readComparisonBrokerBody(t, r)
					object, err := ciphertest.VerifyRequestObject(body["request"], "http://"+r.Host, time.Minute, time.Now())
					if err != nil || len(object.Details) != 1 || object.Details[0].Identifier != profile ||
						!slices.Equal(object.Details[0].Locations, []string{comparisonTestTarget}) || object.Thumbprint != sessionKey {
						t.Errorf("grant request did not sign the configured profile and exact target: %v", err)
					}
					if row.deny {
						fmt.Fprint(w, `{"state":"denied","request_id":"request-1","detail":"profile refused"}`)
						return
					}
					id := comparisonGrantID
					if row.rotate && releases.Load() > 0 {
						id = comparisonNextGrantID
					}
					fmt.Fprintf(w, `{"state":"granted","request_id":"request-1","grant_id":%q}`, id)
				case "/v1/grants/" + comparisonGrantID + "/values", "/v1/grants/" + comparisonNextGrantID + "/values":
					releaseNumber := releases.Add(1)
					wantID, token := comparisonGrantID, comparisonTestToken
					if row.rotate && releaseNumber > 1 {
						wantID, token = comparisonNextGrantID, comparisonRotatedToken
					}
					if r.URL.Path != "/v1/grants/"+wantID+"/values" {
						t.Errorf("the release did not name the granted record: %s", r.URL.Path)
					}
					if row.stalePolicy {
						w.Header().Set("Retry-After", "3600")
						w.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprint(w, `{"code":"POLICY_STALE","error":"policy is stale"}`)
						return
					}
					target, expiry := comparisonTestTarget, time.Now().Add(time.Hour)
					if row.wrongTarget {
						target = "https://github.com/example/unrelated"
					}
					if row.expired {
						expiry = time.Now().Add(-time.Minute)
					}
					account := "Example"
					if row.wrongAccount {
						account = "Unrelated"
					}
					value, err := json.Marshal(map[string]any{"installations": map[string]any{account: map[string]any{
						"installation_id": 987, "token": token, "expires_at": expiry,
					}}})
					if err != nil {
						t.Errorf("encode fixture installation: %v", err)
					}
					answer := map[string]any{"locations": []string{target}, "values": map[string]string{profile: string(value)}}
					if row.rotate && releaseNumber == 1 {
						answer["expires_at"] = time.Now().Add(20 * time.Second)
					}
					if row.partial {
						answer["github_left_out"] = map[string]any{comparisonTestProfile: map[string][]string{"example": {"contents"}}}
					}
					writeComparisonBrokerAnswer(t, w, answer)
				default:
					t.Errorf("unexpected broker request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer broker.Close()
			if row.outage {
				broker.Close()
			}
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gitHubCalls.Add(1)
				if row.scheduler && r.Header.Get("Authorization") == "" {
					http.NotFound(w, r)
					return
				}
				wantToken := comparisonTestToken
				if row.rotate && r.URL.Path == "/repos/example/widgets/pulls/7" {
					wantToken = comparisonRotatedToken
				}
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+wantToken {
					t.Errorf("GitHub received an unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/repos/example/widgets":
					fmt.Fprint(w, `{"id":123456789,"full_name":"example/widgets","private":true,"default_branch":"main"}`)
				case "/repos/example/widgets/git/ref/heads/main":
					fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, comparisonTestSHA)
				case "/repos/example/widgets/compare/main..." + comparisonTestSHA:
					fmt.Fprint(w, `{"status":"behind"}`)
				case "/repos/example/widgets/pulls/7":
					fmt.Fprint(w, `{"number":7,"state":"closed","merged":true}`)
				default:
					t.Errorf("unexpected GitHub path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer github.Close()
			identity := podToken
			if row.wrongIdentity {
				identity = comparisonPodToken("other-reader")
			}
			tokenFile := writeFile(t, "projected-token", identity+"\n")
			settings := map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
				"DISPATCH_AGENT_SECRETS_URL":                broker.URL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile,
				"DISPATCH_GITHUB_API_BASE":                  github.URL,
			}
			if row.scheduler {
				delete(settings, "DISPATCH_GITHUB_READ_BROKER_PROFILE")
				delete(settings, "DISPATCH_GITHUB_READ_REPOSITORY")
				delete(settings, "DISPATCH_GITHUB_READ_BROKER_SERVICE")
				for name, value := range bundleFixtureSettings() {
					settings["DISPATCH_CODEGRAPH_"+name] = value
				}
				settings["DISPATCH_ROLES"] = "codegraph-bases"
				settings["DISPATCH_CODEGRAPH_PRIVATE_SOURCES"] = "github.com/" + comparisonTestRepo
				settings["DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILE"] = profile
				settings["DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE"] = service
				boot := resolveWith(t, settings)
				reader, err := newCodegraphGitHubClient(boot, nil)
				if err != nil {
					t.Fatal(err)
				}
				backend := codegraphBackend{config: boot.Codegraph, github: reader}
				head, err := backend.Head(t.Context(), codegraphsched.Source{
					Repo: "github.com/" + comparisonTestRepo, RepositoryID: 123456789, DefaultBranch: "main",
				})
				if row.deny {
					if err == nil || !strings.Contains(err.Error(), "denied") || head != "" || gitHubCalls.Load() != 0 {
						t.Fatalf("denied private grant: head=%q, error=%v, GitHub requests=%d, want a refusal before GitHub", head, err, gitHubCalls.Load())
					}
					return
				}
				if err != nil || head != comparisonTestSHA || gitHubCalls.Load() != 2 || releases.Load() != 1 {
					t.Fatalf("private branch: head=%q, error=%v, GitHub requests=%d, broker releases=%d", head, err, gitHubCalls.Load(), releases.Load())
				}
				bundleToken, repoID, err := backend.sourceBundleContentsAccess(t.Context(), "example", "widgets")
				if err != nil || repoID != 123456789 || bundleToken != comparisonTestToken || releases.Load() != 1 {
					t.Fatalf("bundle access: ID=%d, scoped token=%t, error=%v, broker releases=%d", repoID, bundleToken == comparisonTestToken, err, releases.Load())
				}
				return
			}
			boot := resolveWith(t, settings)
			app, err := appContextFor(t, boot, routes.AppContextOptions{})
			if err != nil {
				t.Fatalf("configure without an App key: %v", err)
			}
			if app.GitHub() != nil || brokerCalls.Load() != 0 || gitHubCalls.Load() != 0 {
				t.Fatal("reader configuration enabled the App client or sent requests at boot")
			}
			if _, err := app.GitHub().ListInstallations(t.Context()); !errors.Is(err, githubapp.ErrNoAppKey) {
				t.Errorf("App installations read: %v, want no App key", err)
			}
			reader := app.APIDeps().ResultsGitHub
			if reader == nil {
				t.Fatal("no results comparison reader")
			}
			if _, err := reader.ListInstallations(t.Context()); !errors.Is(err, githubapp.ErrNoAppKey) {
				t.Errorf("comparison client installations read: %v, want no App key", err)
			}
			name := "widgets"
			if row.foreignRepo {
				name = "unrelated"
			}
			ctx := t.Context()
			if row.stalePolicy {
				if _, bounded := ctx.Deadline(); bounded {
					t.Fatal("the foreground deadline control needs an uncapped parent context")
				}
			}
			token, err := reader.RepositoryToken(ctx, "example", name)
			if row.stalePolicy && (!errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil) {
				t.Errorf("grant release error = %v, parent error = %v; want the reader's own deadline", err, ctx.Err())
			}
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) || token != "" || gitHubCalls.Load() != 0 {
					t.Errorf("wanted refusal containing %q, no token and no GitHub call: err=%v, token returned=%v, GitHub calls=%d", row.refusal, err, token != "", gitHubCalls.Load())
				}
				if got := brokerCalls.Load(); got != row.brokerCalls {
					t.Errorf("broker received %d calls, want %d", got, row.brokerCalls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			held, err := reader.CommitOnBranch(t.Context(), token, "example", "widgets", "main", comparisonTestSHA)
			if err != nil || !held || gitHubCalls.Load() != 1 {
				t.Fatalf("compare: held=%v, err=%v, GitHub calls=%d", held, err, gitHubCalls.Load())
			}
			if got := reader.TokenScope(token); got != githubapp.InstallationScope(987) {
				t.Errorf("rate-limit scope = %q, want installation 987", got)
			}
			wantReleases, wantBrokerCalls := int32(1), int32(4)
			wantNext := token
			if row.rotate {
				if err := os.WriteFile(tokenFile, []byte(rotatedPodToken+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				wantReleases, wantBrokerCalls = 2, 7
				wantNext = comparisonRotatedToken
			}
			openOrMerged, err := delivery.PullRequestOpenOrMerged(t.Context(), reader, comparisonTestRepo, 7)
			if err != nil || !openOrMerged || gitHubCalls.Load() != 2 {
				t.Fatalf("direct pull read: open or merged=%v, err=%v, GitHub calls=%d", openOrMerged, err, gitHubCalls.Load())
			}
			again, err := reader.RepositoryToken(t.Context(), "EXAMPLE", "Widgets")
			if err != nil || again != wantNext || releases.Load() != wantReleases || brokerCalls.Load() != wantBrokerCalls {
				t.Errorf("reuse live token: expected token received=%v, err=%v, releases=%d (want %d), broker calls=%d (want %d)", again == wantNext, err, releases.Load(), wantReleases, brokerCalls.Load(), wantBrokerCalls)
			}
		})
	}
}

func TestGitHubComparisonReaderRefusesBothCredentialModes(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{
		"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
		"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
		"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL":                "http://127.0.0.1:1",
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "projected-token", comparisonPodToken("example-reader")),
	})
	app, err := appContextFor(t, boot, routes.AppContextOptions{App: &auth.AppConfig{PEM: "unused"}})
	if app != nil || err == nil || !strings.Contains(err.Error(), "DISPATCH_GITHUB_READ_BROKER_PROFILE") {
		t.Fatalf("both credential modes: app built=%v, error=%v", app != nil, err)
	}
}

func comparisonPodToken(account string) string {
	return comparisonPodTokenWithSignature(account, "initial fixture signature")
}

func comparisonPodTokenWithSignature(account, signature string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	claims := fmt.Sprintf(`{"sub":"system:serviceaccount:example:%s","kubernetes.io":{"pod":{"uid":"pod-uid"}}}`, account)
	return header + "." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + "." + base64.RawURLEncoding.EncodeToString([]byte(signature))
}

func readComparisonBrokerBody(t *testing.T, r *http.Request) map[string]string {
	t.Helper()
	var fields map[string]string
	if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
		t.Errorf("decode broker request: %v", err)
	}
	return fields
}

func writeComparisonBrokerAnswer(t *testing.T, w http.ResponseWriter, answer map[string]any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		t.Errorf("encode broker response: %v", err)
	}
}
