package secrets_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

const serviceAccountEmail = "dev-aditya@example-identities.iam.gserviceaccount.com"

const serviceAccountPath = "/v1/projects/-/serviceAccounts/" + serviceAccountEmail + ":generateAccessToken"

const serviceAccountValue = `{"service_account":"` + serviceAccountEmail + `"}`

const brokerOwnToken = "broker-own-token-4c91"

func brokerSource() oauth2.TokenSource {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: brokerOwnToken, TokenType: "Bearer"})
}

func iamServer(t *testing.T, handle http.HandlerFunc) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handle(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func TestGoogleServiceAccountMintImpersonatesTheStoredAccount(t *testing.T) {
	var gotPath, gotMethod, gotAuthorization, gotContentType, gotBody string
	server, calls := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotPath, gotMethod = r.URL.Path, r.Method
		gotAuthorization, gotContentType, gotBody = r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(body)
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "imp" + "ersonated-access-token", "expireTime": "2026-11-06T13:00:00Z"})
	})

	minter := &secrets.GoogleServiceAccount{
		BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
		Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail},
	}
	got, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue})
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if got.Value != "impersonated-access-token" {
		t.Fatalf("Mint = %q, want the bare access token", got.Value)
	}
	if want := time.Date(2026, 11, 6, 13, 0, 0, 0, time.UTC); !got.Expires.Equal(want) {
		t.Fatalf("Mint's expiry = %v, want %v, the expireTime Google answered", got.Expires, want)
	}
	if calls.Load() != 1 {
		t.Fatalf("the IAM endpoint saw %d calls, want 1", calls.Load())
	}
	if gotMethod != http.MethodPost || gotPath != serviceAccountPath {
		t.Fatalf("the IAM endpoint was asked %s %s, want POST %s", gotMethod, gotPath, serviceAccountPath)
	}
	if gotAuthorization != "Bearer "+brokerOwnToken {
		t.Fatalf("Authorization = %q, want the broker's own bearer token", gotAuthorization)
	}
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotContentType)
	}
	var sent struct {
		Scope    []string `json:"scope"`
		Lifetime string   `json:"lifetime"`
	}
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil {
		t.Fatalf("the request body %q is not JSON: %v", gotBody, err)
	}
	if len(sent.Scope) != 1 || sent.Scope[0] != "https://www.googleapis.com/auth/cloud-platform" || sent.Lifetime != "3600s" {
		t.Fatalf("the request body named scope %v and lifetime %q, want the cloud-platform scope and 3600s", sent.Scope, sent.Lifetime)
	}
}

func TestGoogleServiceAccountMintUsesOnlyTheProfilesSource(t *testing.T) {
	const source = "broker-source@example-project.iam.gserviceaccount.com"
	const sourcePath = "/v1/projects/-/serviceAccounts/" + source + ":generateAccessToken"
	const sourceToken = "intermediate-fixture-token"
	const targetToken = "target-fixture-token"
	const emailScope = "https://www.googleapis.com/auth/userinfo.email"
	for _, tc := range []struct {
		name          string
		profile       string
		sourceAllowed bool
		paths         []string
	}{
		{"unset profile uses the broker", "OTHER", true, []string{serviceAccountPath}},
		{"configured profile uses the named source", "DELEGATED", true, []string{sourcePath, serviceAccountPath}},
		{"source denied with no fallback to the broker", "DELEGATED", false, []string{sourcePath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			server, calls := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				var body secrets.GenerateAccessTokenRequest
				if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("IAM request was not a JSON POST")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				token, caller, scope, lifetime := targetToken, brokerOwnToken, emailScope, "3600s"
				if r.URL.Path == sourcePath {
					token, scope, lifetime = sourceToken, secrets.GoogleCloudPlatformScope, "300s"
				} else if tc.profile == "DELEGATED" {
					caller = sourceToken
				}
				if r.Header.Get("Authorization") != "Bearer "+caller || !slices.Equal(body.Scope, []string{scope}) || body.Lifetime != lifetime {
					t.Error("IAM request used the wrong caller, scopes or lifetime")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.URL.Path == sourcePath && !tc.sourceAllowed {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"error":{"status":"PERMISSION_DENIED","message":"refusal-body-fixture"}}`)
					return
				}
				_ = json.NewEncoder(w).Encode(secrets.GenerateAccessTokenAnswer{AccessToken: token})
			})
			minter := &secrets.GoogleServiceAccount{
				BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
				Accounts:    map[string]string{"DELEGATED": serviceAccountEmail},
				MintSources: map[string]string{"DELEGATED": source},
			}
			got, err := minter.Mint(t.Context(), secrets.MintRequest{
				Name: tc.profile, Source: "DELEGATED", Value: serviceAccountValue, GoogleScopes: []string{emailScope},
			})
			if tc.sourceAllowed {
				if err != nil || got.Value != targetToken {
					t.Fatalf("Mint did not release exactly the target token: %v", err)
				}
			} else if !errors.Is(err, secrets.ErrMintRefused) || got.Value != "" || strings.Contains(err.Error(), "refusal-body-fixture") {
				t.Fatalf("Mint did not refuse without revealing Google's response: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if calls.Load() != int64(len(tc.paths)) || !slices.Equal(paths, tc.paths) {
				t.Fatalf("IAM requests = %q, want %q", paths, tc.paths)
			}
		})
	}
}

func TestGoogleServiceAccountMintSourceCannotMintAnotherTarget(t *testing.T) {
	server, calls := iamServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a mismatched target reached IAM")
		w.WriteHeader(http.StatusBadRequest)
	})
	minter := &secrets.GoogleServiceAccount{
		BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
		Accounts: map[string]string{
			"PROFILE": "other-target@example-project.iam.gserviceaccount.com",
			"STORED":  serviceAccountEmail,
		},
		MintSources: map[string]string{"PROFILE": "broker-source@example-project.iam.gserviceaccount.com"},
	}
	req := secrets.MintRequest{Name: "PROFILE", Source: "STORED", Value: serviceAccountValue}
	if _, err := minter.Mint(t.Context(), req); !errors.Is(err, secrets.ErrMintNotBound) || calls.Load() != 0 {
		t.Fatalf("Mint for a mismatched target = %v with %d IAM requests, want binding refusal without a request", err, calls.Load())
	}
}

func TestGoogleServiceAccountMintNamesGooglesVerdict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		class    string
		attempts int64
	}{
		{"refused", http.StatusForbidden, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"caller does not have permission"}}`, "refused", 1},
		{"outage", http.StatusServiceUnavailable, `{"error":{"code":503,"status":"UNAVAILABLE","message":"backend unavailable"}}`, "upstream", 3},
		{"timeout", http.StatusRequestTimeout, `{"error":{"code":408,"status":"UNAVAILABLE","message":"backend unavailable"}}`, "upstream", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := iamServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			})

			retry, _, _ := testRetry(atTheTop)
			minter := &secrets.GoogleServiceAccount{
				BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
				Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail}, Retry: retry,
			}
			_, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue})
			if err == nil || secrets.MintErrorClass(err) != tc.class {
				t.Fatalf("Mint error = %v (class %s), want class %s", err, secrets.MintErrorClass(err), tc.class)
			}
			if calls.Load() != tc.attempts || int64(secrets.MintAttempts(err)) != tc.attempts {
				t.Fatalf("Mint asked the IAM endpoint %d times (%d attempts); want %d", calls.Load(), secrets.MintAttempts(err), tc.attempts)
			}
			for _, quoted := range []string{"caller does not have permission", "backend unavailable", "PERMISSION_DENIED", "UNAVAILABLE"} {
				if strings.Contains(err.Error(), quoted) {
					t.Fatalf("Mint error %q quotes Google's body %q", err, quoted)
				}
			}
		})
	}
}

func TestGoogleServiceAccountMintErrorsQuoteNoToken(t *testing.T) {
	const minted = "impersonated-access-token-7ab2"
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"refusal echoing the tokens", http.StatusForbidden, `{"error":{"message":"` + brokerOwnToken + ` ` + minted + ` ` + serviceAccountEmail + `"}}`},
		{"an answer that is no JSON object", http.StatusOK, brokerOwnToken + " " + minted},
		{"an answer with no token", http.StatusOK, `{"expireTime":"2026-11-06T13:00:00Z"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := iamServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})

			minter := &secrets.GoogleServiceAccount{
				BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
				Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail},
			}
			_, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue})
			if err == nil {
				t.Fatal("Mint: want an error")
			}
			if class := secrets.MintErrorClass(err); class != "refused" && class != "upstream" {
				t.Fatalf("Mint error = %v, class %s; want refused or upstream", err, class)
			}
			for _, secret := range []string{brokerOwnToken, minted, serviceAccountValue, tc.body} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("Mint error %q quotes %q", err, secret)
				}
			}
		})
	}
}

func TestGoogleServiceAccountMintRefusesAValueThatIsNoServiceAccount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"a person's email", `{"service_account":"aditya@example.com"}`},
		{"a person's email at the service account domain", `{"service_account":"aditya@example.com.iam.gserviceaccount.com."}`},
		{"two accounts", `{"service_account":"dev-aditya@p.iam.gserviceaccount.com,dev-sami@p.iam.gserviceaccount.com"}`},
		{"an empty field", `{"service_account":""}`},
		{"a missing field", `{"project":"example-identities"}`},
		{"no JSON object", "dev-aditya@example-identities.iam.gserviceaccount.com"},
		{"a path of its own", `{"service_account":"../../projects/other/serviceAccounts/x@p.iam.gserviceaccount.com"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := iamServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "imp" + "ersonated-access-token"})
			})

			_, err := (&secrets.GoogleServiceAccount{BaseURL: server.URL, HTTP: server.Client()}).
				Mint(t.Context(), secrets.MintRequest{Value: tc.value})
			if err == nil || secrets.MintErrorClass(err) != "stored-value" {
				t.Fatalf("Mint error = %v (class %s), want class stored-value", err, secrets.MintErrorClass(err))
			}
			if calls.Load() != 0 {
				t.Fatalf("the IAM endpoint saw %d calls for a value that is no service account, want none", calls.Load())
			}
		})
	}
}

func TestGoogleServiceAccountResolvesItsOwnCredentialsOnce(t *testing.T) {
	var resolutions atomic.Int64
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			t.Errorf("the broker's own-credential endpoint was asked %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		resolutions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": brokerOwnToken, "token_type": "Bearer", "expires_in": 3600,
		})
	}))
	t.Cleanup(own.Close)
	credentials, err := json.Marshal(map[string]string{
		"type":               "authorized_user",
		"client_id":          "example-broker.apps.googleusercontent.example",
		"cli" + "ent_secret": "example-broker-secret",
		"ref" + "resh_token": "example-broker-refresh-token",
		"token_uri":          own.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "application_default_credentials.json")
	if err := os.WriteFile(path, credentials, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)

	server, calls := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+brokerOwnToken {
			t.Errorf("the IAM endpoint was called with Authorization %q, want the broker's own bearer token", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "imp" + "ersonated-access-token"})
	})

	minter := &secrets.GoogleServiceAccount{
		BaseURL: server.URL, HTTP: server.Client(),
		Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail},
	}
	for mint := 1; mint <= 2; mint++ {
		got, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue})
		if err != nil || got.Value != "impersonated-access-token" {
			t.Fatalf("mint %d = %q, %v; want the bare access token", mint, got.Value, err)
		}
	}
	if resolutions.Load() != 1 {
		t.Errorf("two mints resolved the broker's own credentials %d times, want once", resolutions.Load())
	}
	if calls.Load() != 2 {
		t.Errorf("the IAM endpoint saw %d calls, want one per mint", calls.Load())
	}
}

func TestGoogleServiceAccountScopes(t *testing.T) {
	for _, tc := range []struct {
		name string
		tag  string
		want []string
	}{
		{"the scopes its tag names", "apps.groups.settings admin.directory.group", []string{
			"https://www.googleapis.com/auth/admin.directory.group",
			"https://www.googleapis.com/auth/apps.groups.settings",
		}},
		{"no scopes at all", "", []string{"https://www.googleapis.com/auth/cloud-platform"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var secret policy.Secret
			if tc.tag != "" {
				parsed, err := policy.ParseScopes(tc.tag)
				if err != nil {
					t.Fatalf("ParseScopes(%q): %v", tc.tag, err)
				}
				secret.Scopes = parsed
			}
			var sent struct {
				Scope    []string `json:"scope"`
				Lifetime string   `json:"lifetime"`
			}
			server, _ := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					t.Errorf("the request body is no JSON object of its fields: %v", err)
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "imp" + "ersonated-access-token"})
			})

			minter := &secrets.GoogleServiceAccount{
				BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
				Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail},
			}
			if _, err := minter.Mint(t.Context(), secrets.MintRequest{
				Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue, GoogleScopes: secret.ScopeURLs(),
			}); err != nil {
				t.Fatalf("Mint: %v", err)
			}
			if !slices.Equal(sent.Scope, tc.want) {
				t.Errorf("the request named scope %v, want exactly %v", sent.Scope, tc.want)
			}
			if sent.Lifetime != "3600s" {
				t.Errorf("the request named lifetime %q, want the fixed 3600s", sent.Lifetime)
			}
		})
	}
}

func TestAGoogleProfileAsksForItsOwnScopes(t *testing.T) {
	source := policytest.TypeSecret("GCP_FLEET", "ada@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, serviceAccountValue)
	source.Tags[policy.TagScopes] = "bigquery cloud-platform"
	current := policytest.ProfiledCurrent(t, memory.New(source),
		policytest.ProfilesFile(`{"name": "GCP_FLEET_BIGQUERY", "source": "GCP_FLEET", "google": {"scopes": ["bigquery"]}}`))
	served, ok := current.Get().Secrets["GCP_FLEET_BIGQUERY"]
	if !ok {
		t.Fatalf("the policy serves no GCP_FLEET_BIGQUERY: refused %v", current.Get().Refused)
	}
	var sent struct {
		Scope []string `json:"scope"`
	}
	server, _ := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Errorf("the request body is no JSON object of its fields: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "imp" + "ersonated-access-token"})
	})
	minter := &secrets.GoogleServiceAccount{
		BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(),
		Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail},
	}
	if _, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "GCP_FLEET_BIGQUERY", Source: served.Profile.Source, Value: serviceAccountValue, GoogleScopes: served.ScopeURLs()}); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if want := []string{"https://www.googleapis.com/auth/bigquery"}; !slices.Equal(sent.Scope, want) {
		t.Fatalf("the request named scope %v, want the profile's own, %v", sent.Scope, want)
	}
}

func TestGoogleServiceAccountBindingRefusesAnUnboundSecret(t *testing.T) {
	const otherAccount = "dev-sami@example-identities.iam.gserviceaccount.com"
	const otherValue = `{"service_account":"` + otherAccount + `"}`
	server, calls := iamServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "imp" + "ersonated-access-token"})
	})
	accounts := map[string]string{"DEV_PERSON": serviceAccountEmail}
	bound := &secrets.GoogleServiceAccount{
		BaseURL: server.URL, HTTP: server.Client(), Source: brokerSource(), Accounts: accounts,
	}

	for _, req := range []secrets.MintRequest{
		{Name: "DEV_PERSON", Source: "DEV_PERSON", Value: serviceAccountValue},
		{Name: "DEV_PERSON_READER", Source: "DEV_PERSON", Value: serviceAccountValue},
	} {
		got, err := bound.Mint(t.Context(), req)
		if err != nil || got.Value != "impersonated-access-token" {
			t.Fatalf("Mint of %s, of the bound secret %s = %q, %v; want the bare access token", req.Name, req.Source, got.Value, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("the bound mints made %d requests, want two", calls.Load())
	}
	for _, tc := range []struct {
		name  string
		req   secrets.MintRequest
		names []string
	}{
		{"a stored value naming another person's account",
			secrets.MintRequest{Name: "DEV_PERSON", Source: "DEV_PERSON", Value: otherValue},
			[]string{"DEV_PERSON", serviceAccountEmail}},
		{"a secret the deployment binds to nothing",
			secrets.MintRequest{Name: "GCP_ADMIN", Source: "GCP_ADMIN", Value: serviceAccountValue},
			[]string{"GCP_ADMIN"}},
		{"a profile of a secret the deployment binds to nothing",
			secrets.MintRequest{Name: "GCP_ADMIN_READER", Source: "GCP_ADMIN", Value: serviceAccountValue},
			[]string{"GCP_ADMIN_READER", "GCP_ADMIN"}},
		{"a profile whose own name the deployment binds, of a secret it does not",
			secrets.MintRequest{Name: "DEV_PERSON", Source: "GCP_ADMIN", Value: serviceAccountValue},
			[]string{"DEV_PERSON", "GCP_ADMIN"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
			minter := &secrets.GoogleServiceAccount{
				BaseURL: server.URL, HTTP: server.Client(), Accounts: accounts,
			}
			_, err := minter.Mint(t.Context(), tc.req)
			if !errors.Is(err, secrets.ErrMintNotBound) || secrets.MintErrorClass(err) != "binding" {
				t.Fatalf("Mint = %v (class %s), want ErrMintNotBound of class binding: the binding is weighed before the broker's own credential, which is absent here and refuses as ErrMintUpstream", err, secrets.MintErrorClass(err))
			}
			for _, named := range tc.names {
				if !strings.Contains(err.Error(), named) {
					t.Errorf("Mint error %q does not name %q", err, named)
				}
			}
			for _, withheld := range []string{tc.req.Value, otherAccount} {
				if strings.Contains(err.Error(), withheld) {
					t.Errorf("Mint error %q quotes %q", err, withheld)
				}
			}
			if calls.Load() != 2 {
				t.Errorf("a refused mint left the IAM endpoint at %d requests, want the bound mints' two", calls.Load())
			}
		})
	}
}
