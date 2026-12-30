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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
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
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var brokerCalls, releases, gitHubCalls atomic.Int32
			podToken := comparisonPodToken("example-reader")
			rotatedPodToken := comparisonPodTokenWithSignature("example-reader", "rotated fixture signature")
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
					if err != nil || object.Service() != comparisonTestService || len(object.Details) != 1 || object.Details[0].Identifier != "pod-uid" {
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
					if err != nil || len(object.Details) != 1 || object.Details[0].Identifier != comparisonTestProfile ||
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
					answer := map[string]any{"locations": []string{target}, "values": map[string]string{comparisonTestProfile: string(value)}}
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
			brokerURL := broker.URL
			if row.outage {
				brokerURL = "http://" + testport.Refused(t)
			}
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gitHubCalls.Add(1)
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
			boot := resolveWith(t, map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
				"DISPATCH_AGENT_SECRETS_URL":                brokerURL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile,
				"DISPATCH_GITHUB_API_BASE":                  github.URL,
			})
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

func TestResultsReaderOnlyReconcileRetriesParkedGitHubAuthority(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	var externalCalls atomic.Int32
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalCalls.Add(1)
		t.Errorf("authority replay sent an external request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(external.Close)
	boot := resolveWith(t, map[string]string{
		"DISPATCH_GITHUB_READ_BROKER_PROFILE":           comparisonTestProfile,
		"DISPATCH_GITHUB_READ_REPOSITORY":               comparisonTestRepo,
		"DISPATCH_GITHUB_READ_BROKER_SERVICE":           comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL":                    external.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE":     writeFile(t, "projected-token", comparisonPodToken("example-reader")),
		"DISPATCH_GITHUB_API_BASE":                      external.URL,
		"DISPATCH_MERGE_WINDOW_REPOS":                   comparisonTestRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL":              external.URL,
		"DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE": "EXAMPLE_CONTENTS_READ",
	})
	app, err := appContextFor(t, boot, routes.AppContextOptions{Store: database, Lifetime: ctx})
	if err != nil {
		t.Fatal(err)
	}
	state := startupState{appCtx: app, mergeWindow: boot.MergeWindowRepos}
	if app.GitHub() != nil || app.APIDeps().ResultsGitHub == nil ||
		state.deliveryGitHubReader() != app.APIDeps().ResultsGitHub {
		t.Fatal("control: expected the configured merge window to give intake a results reader without an App client")
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token)
			values ('https://issuer.example', 'octocat', 'connected', 42, 'octocat', 'gh1:fixture');
		insert into github_reader_proofs
			(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
			select issuer, subject, github_user_id, connection_generation, token_generation, 'example/widgets', 0, true, clock_timestamp()
			from github_connections;
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since)
			values ('keyless-revocation', 'notifications.github.authorization',
				'{"kind":"github_app_authorization","action":"revoked","github_user_id":"42"}',
				'github_app_authorization', 'revoked', now() - interval '35 days'),
			('keyless-pull', 'notifications.github.example.widgets.pr.7',
				'{"kind":"pr","action":"closed","repo":"example/widgets","number":"7","merged":"true"}',
				'pr', 'closed', now() - interval '1 day');
		alter table github_reader_proofs rename to github_reader_proofs_unavailable
	`); err != nil {
		t.Fatal(err)
	}

	reconcile := delivery.NewReconcile(database.Pool, app.GitHub(), events.NewBroker(), delivery.NewAttributor()).
		FirstPassAtStart().TickEvery(200 * time.Millisecond)
	leases := storetest.Leases(t, database.Pool)
	running, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		reconcile.Run(running, leases)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the delivery reconcile to stop", stopped)
	}()
	testwait.Eventually(t, "the keyless delivery reconcile to record a failed authority attempt", func() bool {
		select {
		case <-stopped:
			t.Fatal("the delivery reconcile exited before attempting the parked revocation")
		default:
		}
		var attempts int
		var connection string
		if err := database.Pool.QueryRow(ctx, `select attempts, (select state from github_connections where subject = 'octocat')
			from delivery_owed_envelopes where delivery_guid = 'keyless-revocation'`).Scan(&attempts, &connection); err != nil {
			t.Fatal(err)
		}
		if connection != "connected" {
			t.Fatalf("an incomplete revocation changed the connection to %s", connection)
		}
		return attempts > 0
	})
	if _, err := database.Pool.Exec(ctx, `alter table github_reader_proofs_unavailable rename to github_reader_proofs`); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the delivery reconcile to discharge the revocation after PostgreSQL recovers", func() bool {
		var owed bool
		if err := database.Pool.QueryRow(ctx, `select exists(select 1 from delivery_owed_envelopes where delivery_guid = 'keyless-revocation')`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return !owed
	})
	var connection string
	var token, pullUntouched, fullPassRan bool
	var proofs, effects int
	if err := database.Pool.QueryRow(ctx, `select state, access_token is not null,
		(select count(*) from github_reader_proofs where github_user_id = 42),
		(select count(*) from applied_deliveries where delivery_id = 'keyless-revocation' and effect = 'github_authority'),
		exists(select 1 from delivery_owed_envelopes where delivery_guid = 'keyless-pull' and attempts = 0),
		exists(select 1 from duty_passes where lease = 'delivery-reconcile')
		from github_connections where subject = 'octocat'`).Scan(&connection, &token, &proofs, &effects, &pullUntouched, &fullPassRan); err != nil {
		t.Fatal(err)
	}
	if connection != "reconnect_required" || token || proofs != 0 || effects != 1 {
		t.Errorf("revocation recovery left the connection %s with token=%t, %d proofs and %d effects", connection, token, proofs, effects)
	}
	if !pullUntouched || fullPassRan {
		t.Errorf("keyless reconcile left PR debt untouched=%t and ran full reconcile=%t, want only authority debt replay", pullUntouched, fullPassRan)
	}
	if got := externalCalls.Load(); got != 0 {
		t.Errorf("authority replay made %d external requests, want zero", got)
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
