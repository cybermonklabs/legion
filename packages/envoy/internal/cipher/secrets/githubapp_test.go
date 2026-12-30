package secrets_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
)

var testAppKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

type mintedInstallation struct {
	InstallationID int64     `json:"installation_id"`
	Token          string    `json:"token"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type mintedGitHubApp struct {
	Installations map[string]mintedInstallation `json:"installations"`
}

func githubAppValue(t *testing.T, appID string, key *rsa.PrivateKey) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{
		"app_id":      appID,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func mintFor(value string, accounts ...string) secrets.MintRequest {
	return secrets.MintRequest{Value: value, GitHub: readScope(accounts...)}
}

var listedHolding = map[string]string{"contents": "write", "metadata": "read"}

func readToken(token, expiresAt string) map[string]any {
	return map[string]any{"token": token, "expires_at": expiresAt, "permissions": map[string]string{"contents": "read"}}
}

func verifyAppJWT(t *testing.T, authorization string, public *rsa.PublicKey, appID string, now time.Time) {
	t.Helper()
	jwt := strings.TrimPrefix(authorization, "Bearer ")
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("authorization has %d JWT parts, want 3", len(parts))
	}
	decode := func(part string, destination any) {
		t.Helper()
		bytes, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(bytes, destination); err != nil {
			t.Fatal(err)
		}
	}
	var header struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
	}
	decode(parts[0], &header)
	if header.Algorithm != "RS256" || header.Type != "JWT" {
		t.Fatalf("JWT header = %+v, want RS256 JWT", header)
	}
	var claims struct {
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		Issuer    string `json:"iss"`
	}
	decode(parts[1], &claims)
	if claims.IssuedAt != now.Add(-time.Minute).Unix() || claims.ExpiresAt != now.Add(9*time.Minute).Unix() || claims.Issuer != appID {
		t.Fatalf("JWT claims = %+v, want iat=%d exp=%d iss=%q", claims, now.Add(-time.Minute).Unix(), now.Add(9*time.Minute).Unix(), appID)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(public, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("JWT signature: %v", err)
	}
}

func TestGitHubAppMintSignsJWTAndFollowsPagination(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	const appID = "123456"
	var posts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifyAppJWT(t, r.Header.Get("Authorization"), &key.PublicKey, appID, now)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations" && r.URL.Query().Get("page") == "1":
			installations := make([]map[string]any, 100)
			for index := range installations {
				installations[index] = map[string]any{"id": index + 1, "account": map[string]string{"login": fmt.Sprintf("owner-%03d", index+1)}, "permissions": listedHolding}
			}
			_ = json.NewEncoder(w).Encode(installations)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations" && r.URL.Query().Get("page") == "2":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 101, "account": map[string]string{"login": "second-owner"}, "permissions": listedHolding},
				{"id": 102, "account": map[string]string{"login": "third-owner"}, "permissions": listedHolding},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			posts++
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("installation-token-"+id, now.Add(time.Hour).Format(time.RFC3339)))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	owners := []string{"second-owner", "third-owner"}
	for index := 1; index <= 100; index++ {
		owners = append(owners, fmt.Sprintf("owner-%03d", index))
	}
	value, err := (secrets.GitHubApp{Base: server.URL, HTTP: server.Client(), Now: func() time.Time { return now }}).Mint(t.Context(), mintFor(githubAppValue(t, appID, key), owners...))
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(value.Value), &got); err != nil {
		t.Fatalf("Mint output: %v", err)
	}
	if len(got.Installations) != 102 || posts != 102 {
		t.Fatalf("Mint returned %d installations after %d token requests, want 102", len(got.Installations), posts)
	}
	for owner, wantID := range map[string]int64{"owner-001": 1, "second-owner": 101, "third-owner": 102} {
		installation, ok := got.Installations[owner]
		if !ok || installation.InstallationID != wantID || installation.Token != "installation-token-"+strconv.FormatInt(wantID, 10) || !installation.ExpiresAt.Equal(now.Add(time.Hour)) {
			t.Errorf("installation %q = %+v, want id=%d minted token and expiry", owner, installation, wantID)
		}
	}
}

func TestGitHubAppMintRefusesAppWithoutInstallations(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/installations" {
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode([]any{})
	}))
	defer server.Close()

	_, err = (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "acme"))
	if err == nil || !strings.Contains(err.Error(), "github app 123456 has no installation") {
		t.Fatalf("Mint error = %v, want no-installation error", err)
	}
}

func TestGitHubAppMintSkipsSuspendedInstallations(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		installations []map[string]any
		want          []string
	}{
		"one suspended": {
			installations: []map[string]any{
				{"id": 1, "account": map[string]string{"login": "active-owner"}, "suspended_at": nil, "permissions": listedHolding},
				{"id": 2, "account": map[string]string{"login": "suspended-owner"}, "suspended_at": "2026-10-01T00:00:00Z", "permissions": listedHolding},
			},
			want: []string{"active-owner"},
		},
		"all suspended": {
			installations: []map[string]any{
				{"id": 2, "account": map[string]string{"login": "suspended-owner"}, "suspended_at": "2026-10-01T00:00:00Z", "permissions": listedHolding},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
					_ = json.NewEncoder(w).Encode(tc.installations)
				case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(readToken("installation-token-1", "2026-10-23T13:00:00Z"))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.Error(w, "suspended", http.StatusForbidden)
				}
			}))
			defer server.Close()

			value, err := (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "active-owner", "suspended-owner"))
			if len(tc.want) == 0 {
				if err == nil || !strings.Contains(err.Error(), "github app 123456 has no installation") {
					t.Fatalf("Mint = %q, %v; want no-installation error", value.Value, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			var got mintedGitHubApp
			if err := json.Unmarshal([]byte(value.Value), &got); err != nil {
				t.Fatalf("Mint output: %v", err)
			}
			if len(got.Installations) != len(tc.want) {
				t.Fatalf("Mint installations = %v, want %v", got.Installations, tc.want)
			}
			for _, owner := range tc.want {
				if _, ok := got.Installations[owner]; !ok {
					t.Fatalf("Mint installations = %v, want %q", got.Installations, owner)
				}
			}
		})
	}
}

func TestGitHubAppMintNeverLeaksKeyOnFailure(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "123456", key)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "credentials rejected", http.StatusUnauthorized)
	}))
	defer server.Close()

	_, err = (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).Mint(t.Context(), mintFor(value, "acme"))
	if err == nil {
		t.Fatal("Mint succeeded after a GitHub 401")
	}
	if strings.Contains(err.Error(), value) || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("Mint error leaked the App key: %q", err)
	}
}

func TestGitHubAppMintRejectsCorruptKeyWithoutLeakingIt(t *testing.T) {
	value := `{"app_id":"123456","private_key":"---` + `--BEGIN RSA PRIVATE KEY-----\nprivate-material\n-----END RSA PRIVATE KEY-----"}`
	_, err := (secrets.GitHubApp{}).Mint(t.Context(), mintFor(value, "acme"))
	if err == nil || strings.Contains(err.Error(), "private-material") || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("Mint corrupt key = %v, want a parse error without key material", err)
	}
}

func TestGitHubAppMintAcceptsPKCS8Key(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "account": map[string]string{"login": "owner"}, "permissions": listedHolding}})
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("token-7", "2026-10-23T13:00:00Z"))
		default:
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	if _, err := (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).Mint(t.Context(), mintFor(string(value), "owner")); err != nil {
		t.Fatalf("Mint PKCS8 = %v", err)
	}
}

func TestGitHubAppMintNamesTheClassOfEachFailure(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	answer := func(status int, headers http.Header, body string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for name, values := range headers {
				w.Header()[name] = values
			}
			http.Error(w, body, status)
		}))
		t.Cleanup(server.Close)
		return server
	}
	refused, down := answer(http.StatusUnauthorized, nil, "no"), answer(http.StatusBadGateway, nil, "no")
	timedOut := answer(http.StatusRequestTimeout, nil, "no")
	forbidden := answer(http.StatusForbidden, nil, `{"message":"Resource not accessible by integration"}`)
	primary := answer(http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{"message":"API rate limit exceeded for installation."}`)
	tooMany := answer(http.StatusTooManyRequests, nil, "no")
	secondary := answer(http.StatusForbidden, nil, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
	named := answer(http.StatusForbidden, http.Header{"Retry-After": {"120"}}, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
	forbiddenWaits := answer(http.StatusForbidden, http.Header{"Retry-After": {"120"}}, "no")
	unprocessableWaits := answer(http.StatusUnprocessableEntity, http.Header{"Retry-After": {"120"}}, "no")
	github := func(server *httptest.Server) secrets.GitHubApp {
		return secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}
	}
	value := githubAppValue(t, "1", key)
	unreached := "http://" + testport.Refused(t)
	for name, tc := range map[string]struct {
		app       secrets.GitHubApp
		value     string
		class     string
		rateLimit string
		attempts  int
		refusal   string
	}{
		"stored value is not JSON":                      {secrets.GitHubApp{}, "not json", "stored-value", "", 0, ""},
		"stored key is corrupt":                         {secrets.GitHubApp{}, `{"app_id":"1","private_key":"x"}`, "stored-value", "", 0, ""},
		"GitHub answers 401":                            {github(refused), value, "refused", "", 1, ""},
		"GitHub answers 403":                            {github(forbidden), value, "refused", "", 1, ""},
		"GitHub answers 502":                            {github(down), value, "upstream", "", 3, ""},
		"GitHub answers 408":                            {github(timedOut), value, "upstream", "", 3, ""},
		"GitHub cannot be reached":                      {secrets.GitHubApp{Base: unreached}, value, "upstream", "", 3, ""},
		"GitHub's primary rate limit, 403":              {github(primary), value, "upstream", "a rate limit; retry after 60s", 1, "primary"},
		"GitHub answers 429":                            {github(tooMany), value, "upstream", "a rate limit; retry after 60s", 1, "unclassified"},
		"GitHub's secondary rate limit, 403":            {github(secondary), value, "upstream", "a rate limit; retry after 60s", 1, "secondary"},
		"GitHub's secondary rate limit naming its wait": {github(named), value, "upstream", "a rate limit; retry after 120s", 1, "secondary"},
		"GitHub's 403 naming only its wait":             {github(forbiddenWaits), value, "upstream", "a rate limit; retry after 120s", 1, "secondary"},
		"GitHub's 422 naming only its wait":             {github(unprocessableWaits), value, "upstream", "a rate limit; retry after 120s", 1, "secondary"},
	} {
		t.Run(name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
			app := tc.app
			app.Retry, _, _ = testRetry(atTheTop)
			_, err := app.Mint(t.Context(), mintFor(tc.value, "acme"))
			if got := secrets.MintErrorClass(err); err == nil || got != tc.class {
				t.Fatalf("Mint = %v (class %s); want class %s", err, got, tc.class)
			}
			if said := strings.Contains(err.Error(), "a rate limit"); said != (tc.rateLimit != "") || !strings.Contains(err.Error(), tc.rateLimit) {
				t.Fatalf("Mint = %v; want it to say %q", err, tc.rateLimit)
			}
			if strings.Contains(err.Error(), "few minutes") || strings.Contains(err.Error(), "for installation") {
				t.Fatalf("Mint = %v quotes GitHub's own text", err)
			}
			if got := secrets.MintAttempts(err); got != tc.attempts {
				t.Fatalf("Mint = %v after %d attempts; want %d", err, got, tc.attempts)
			}
			refusals := quotaRefusals(t, &logs)
			if tc.refusal == "" && len(refusals) != 0 || tc.refusal != "" && (len(refusals) != 1 || refusals[0]["class"] != tc.refusal || refusals[0]["installation"] != "app-1" || refusals[0]["app"] != "1") {
				t.Fatalf("Mint wrote the refusal lines %v; want one of class %q under app-1 and App 1 for a rate limit, and none for any other answer", refusals, tc.refusal)
			}
		})
	}
}

func quotaRefusals(t *testing.T, logs *logtest.Buffer) []map[string]any {
	t.Helper()
	var refusals []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == githubrate.QuotaRefusalMsg {
			refusals = append(refusals, line)
		}
	}
	return refusals
}

// Each call the broker makes to GitHub writes the github_quota_refusal line Dispatch writes for each
// attempt GitHub refuses for a rate limit, under the budget the call spends: the App's for a call its
// JSON Web Token signs, which an installations listing, a token request and the read of the App a
// Cloud KMS key version signs for are, Metadata's listing among them, though it counts no mint
// attempt; the installation's for a call its token signs, which a revoke, a give-back's among them,
// and a scope token's check are. Each names the App (app) where the broker knows it: every call of
// a mint, a check or Metadata's listing, and a scope token's check its caller names the App of; a
// give-back holds no App, only the token it hands back. An answer past what the broker reads is
// classed by its headers alone, here none, so unclassified, and writes github_quota_inspection_gap
// beside its refusal.
func TestEachGitHubCallOfTheBrokerLogsItsRateRefusalUnderItsBudget(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := testKMSKeys()
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(kmsVersion(1), keys[0])
	value := githubAppValue(t, "1", key)
	limitedBy := func(status int, header http.Header, body string) reply {
		header = header.Clone()
		header.Set("X-Ratelimit-Resource", "core")
		header.Set("X-Github-Request-Id", "F00D:1:2:3")
		return reply{status: status, header: header, body: body}
	}
	limited := limitedBy(http.StatusForbidden, http.Header{}, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
	waitASecond := limitedBy(http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}}, `{"message":"no"}`)
	pastTheLimit := limitedBy(http.StatusTooManyRequests, http.Header{}, strings.Repeat(" ", 1<<20+1))
	mint := func(check bool) func(context.Context, secrets.GitHubApp) {
		return func(ctx context.Context, app secrets.GitHubApp) {
			_, _ = app.Mint(ctx, secrets.MintRequest{Type: "github-app", Value: value, GitHub: readScope("acme"), Check: check})
		}
	}
	for _, tc := range []struct {
		name    string
		replies []reply
		call    func(context.Context, secrets.GitHubApp)
		budget  string
		app     string
		lines   int
		class   string
	}{
		{"a mint's installations listing", []reply{limited}, mint(false), "app-1", "1", 1, "secondary"},
		{"Metadata's installations listing", []reply{limited}, func(ctx context.Context, app secrets.GitHubApp) {
			_, _ = app.Metadata(ctx, secrets.MintRequest{Type: "github-app", Value: value, GitHub: readScope("acme")})
		}, "app-1", "1", 1, "secondary"},
		{"an installations listing past what the broker reads", []reply{pastTheLimit}, mint(false), "app-1", "1", 1, "unclassified"},
		{"a token request", []reply{installed, limited}, mint(false), "app-1", "1", 1, "secondary"},
		{"a token request refused at two attempts and then answered", []reply{installed, waitASecond, waitASecond, tokenMinted}, mint(false), "app-1", "1", 2, "secondary"},
		{"the read of the App a Cloud KMS key version signs for", []reply{limited}, func(ctx context.Context, app secrets.GitHubApp) {
			app.KMS = &secrets.KMS{Signers: kms.Client()}
			app.KMSKeyVersions = map[string]string{kmsSecretOf(kmsVersion(1)): kmsVersion(1)}
			_ = app.CheckValue(ctx, kmsSecretOf(kmsVersion(1)), policy.TypeGitHubAppKMS, kmsAppValue(t, "1", kmsVersion(1)))
		}, "app-1", "1", 1, "secondary"},
		{"a check's revoke", []reply{installed, tokenMinted, limited}, mint(true), "7", "1", 1, "secondary"},
		{"a give-back's revoke", []reply{limited}, func(ctx context.Context, app secrets.GitHubApp) {
			app.GiveBack(ctx, "APP_KEY", `{"installations":{"acme":{"installation_id":7,"token":"token-7","expires_at":"2026-11-14T13:00:00Z"}}}`,
				githubname.ValueInstallations)
		}, "7", "", 1, "secondary"},
		{"a scope token's check", []reply{limited}, func(ctx context.Context, app secrets.GitHubApp) {
			_, _ = app.TokenLive(ctx, "token-7", 7, "")
		}, "7", "", 1, "secondary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
			retry, _, _ := testRetry(atTheTop)
			up := newScripted(t, tc.replies...)
			tc.call(t.Context(), secrets.GitHubApp{Base: up.server.URL, HTTP: up.server.Client(), Retry: retry})
			if sent := up.requests(); len(sent) != len(tc.replies) {
				t.Fatalf("the broker sent %v; want the %d requests its script answers", sent, len(tc.replies))
			}
			refusals := quotaRefusals(t, &logs)
			if len(refusals) != tc.lines {
				t.Fatalf("the broker wrote the refusal lines %v; want %d, one for each refused attempt", refusals, tc.lines)
			}
			for _, refusal := range refusals {
				if refusal["installation"] != tc.budget || refusal["resource"] != githubrate.Core || refusal["class"] != tc.class || refusal["request_id"] != "F00D:1:2:3" {
					t.Fatalf("the broker wrote the refusal line %v; want a %s refusal of %s's core budget naming GitHub's request id", refusal, tc.class, tc.budget)
				}
				if app, named := refusal["app"]; tc.app == "" && named || tc.app != "" && app != tc.app {
					t.Fatalf("the broker wrote the refusal line %v; want the App %q", refusal, tc.app)
				}
			}
			gaps := 0
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == githubrate.QuotaInspectionGapMsg {
					gaps++
				}
			}
			if want := map[bool]int{true: 1}[tc.class == "unclassified"]; gaps != want {
				t.Fatalf("the broker wrote %d inspection gap lines; want %d", gaps, want)
			}
		})
	}
}

// TestEachNonRateRefusalOfTheBrokerWritesARecordOfItsKind: GitHub refuses a call the broker makes
// for something other than a rate limit: a token request for an installation it suspended, one
// whose App lacks the permission, one an organization's SAML enforcement or IP allow list refuses,
// an installations listing whose App JSON Web Token it does not take (401), and a scope token's
// check whose token it no longer takes (401, which TokenLive answers false). Each writes one
// github_quota_non_rate_refusal line naming its kind, status, budget, App and GitHub's request id,
// so a census of refusals by credential shows it, and no github_quota_refusal or gap line, so no
// count of rate refusals counts it. The named revert: githubrate-non-rate-refusal-writes-nothing.
func TestEachNonRateRefusalOfTheBrokerWritesARecordOfItsKind(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "1", key)
	refused := func(status int, body string) reply {
		return reply{status: status, header: http.Header{"X-Ratelimit-Resource": {"core"}, "X-Github-Request-Id": {"F00D:1:2:3"}}, body: body}
	}
	mint := func(ctx context.Context, app secrets.GitHubApp) {
		_, _ = app.Mint(ctx, secrets.MintRequest{Type: "github-app", Value: value, GitHub: readScope("acme")})
	}
	for _, tc := range []struct {
		name    string
		replies []reply
		call    func(context.Context, secrets.GitHubApp)
		budget  string
		app     string
		status  int
		kind    string
	}{
		{"a token request for a suspended installation", []reply{installed, refused(http.StatusForbidden,
			`{"message":"This installation has been suspended","documentation_url":"https://docs.github.com/rest/apps/apps#create-an-installation-access-token-for-an-app"}`)},
			mint, "app-1", "1", http.StatusForbidden, "suspended_installation"},
		{"a token request the App lacks the permission for", []reply{installed, refused(http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)},
			mint, "app-1", "1", http.StatusForbidden, "permission"},
		{"a token request SAML enforcement refuses", []reply{installed, refused(http.StatusForbidden,
			`{"message":"Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization."}`)},
			mint, "app-1", "1", http.StatusForbidden, "saml_enforcement"},
		{"a token request an IP allow list refuses", []reply{installed, refused(http.StatusForbidden,
			"{\"message\":\"Although you appear to have the correct authorization credentials, the `acme` organization has an IP allow list enabled, and your IP address is not permitted to access this resource.\"}")},
			mint, "app-1", "1", http.StatusForbidden, "ip_allow_list"},
		{"an installations listing whose App JSON Web Token GitHub does not take", []reply{refused(http.StatusUnauthorized,
			`{"message":"A JSON web token could not be decoded","documentation_url":"https://docs.github.com/rest"}`)}, mint, "app-1", "1", http.StatusUnauthorized, "unauthorized"},
		{"a scope token's check whose token GitHub no longer takes", []reply{refused(http.StatusUnauthorized, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest"}`)},
			func(ctx context.Context, app secrets.GitHubApp) {
				if live, err := app.TokenLive(ctx, "token-7", 7, "123456"); live || err != nil {
					t.Errorf("TokenLive = %t, %v; want false, nil for GitHub's 401", live, err)
				}
			}, "7", "123456", http.StatusUnauthorized, "unauthorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
			retry, _, _ := testRetry(atTheTop)
			up := newScripted(t, tc.replies...)
			tc.call(t.Context(), secrets.GitHubApp{Base: up.server.URL, HTTP: up.server.Client(), Retry: retry})
			if sent := up.requests(); len(sent) != len(tc.replies) {
				t.Fatalf("the broker sent %v; want the %d requests its script answers", sent, len(tc.replies))
			}
			var nonRate []map[string]any
			for _, line := range logtest.JSONLines(t, logs.String()) {
				switch line["msg"] {
				case "github_quota_non_rate_refusal":
					nonRate = append(nonRate, line)
				case githubrate.QuotaRefusalMsg, githubrate.QuotaInspectionGapMsg:
					t.Errorf("the broker wrote %v for a refusal of no rate; want no rate refusal and no gap", line)
				}
			}
			if len(nonRate) != 1 {
				t.Fatalf("the broker wrote the non-rate refusal lines %v; want one:\n%s", nonRate, logs.String())
			}
			line := nonRate[0]
			if line["kind"] != tc.kind || line["status"] != float64(tc.status) || line["installation"] != tc.budget || line["app"] != tc.app ||
				line["resource"] != githubrate.Core || line["request_id"] != "F00D:1:2:3" {
				t.Errorf("the broker wrote the non-rate refusal line %v; want kind %s, status %d, installation %s, app %s, resource core and GitHub's request id", line, tc.kind, tc.status, tc.budget, tc.app)
			}
		})
	}
}

// TestAGitHubRefusalOfNoRateIsNoRateLimitOfTheMint: GitHub answers a mint's token request 403
// "Resource not accessible by integration", a refusal of no rate, with X-RateLimit-Remaining 0 and
// its reset a second away, or with a Retry-After of a second. The mint reads that answer by the
// refusal rule that writes its line (githubrate.ReadBody, as githubrate.LogRefusal reads it): it
// counts the attempt refused in broker_mint_attempts_total, not rate_limited, makes no second
// attempt, fails the mint as refused, and writes one github_quota_non_rate_refusal line of kind
// permission and no github_quota_refusal line. The controls keep their rate limit: a primary 403
// (X-RateLimit-Remaining 0, "API rate limit exceeded") and a secondary 403 (Retry-After, "You have
// exceeded a secondary rate limit") are counted rate_limited and retried after their wait, and a
// 429 that names nothing is counted rate_limited, since a 429 is always a refusal. A 422 is read by
// the same rule, a rate refusal only on rate evidence: a 422 with X-RateLimit-Remaining 0 is
// counted rate_limited, retried after its wait, and writes one github_quota_refusal line of class
// primary; a 422 of a validation failure with requests remaining is counted refused, makes no
// second attempt, fails the mint as the scope's refusal (narrowing), and writes no line. A 403 of
// GitHub's abuse wording, or of its hyphenated "secondary rate-limit", with no
// X-RateLimit-Remaining 0 and no Retry-After writes one github_quota_refusal line of class
// secondary, but it is no rate limit of the mint, as before the rule, since the mint's own reading
// names none in it: it is counted refused, makes no second attempt and fails the mint as refused,
// where a rate limit would fail it upstream, which the Airlock answers 503 (may retry). Google's
// answers keep Google's rule (X-RateLimit-Remaining 0 is a rate limit there, a Retry-After alone is
// none), and the Kubernetes API's keep its own (a 429 alone). The named reverts:
// secrets-mint-classifier-reads-headers-first and githubrate-rule-drops-the-422-branch.
func TestAGitHubRefusalOfNoRateIsNoRateLimitOfTheMint(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "1", key)
	answer := func(status int, header http.Header, body string) reply {
		header = header.Clone()
		header.Set("X-Ratelimit-Resource", "core")
		header.Set("X-Github-Request-Id", "F00D:1:2:3")
		return reply{status: status, header: header, body: body}
	}
	const permission = `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest/apps/apps#create-an-installation-access-token-for-an-app","status":"403"}`
	const validation = `{"message":"Validation Failed","errors":[{"resource":"Issue","code":"invalid","field":"title"}],"documentation_url":"https://docs.github.com/rest/apps/apps#create-an-installation-access-token-for-an-app","status":"422"}`
	noneLeft := func(now time.Time) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Second).Unix(), 10)}}
	}
	waitASecond := http.Header{"Retry-After": {"1"}}
	for _, tc := range []struct {
		name    string
		replies func(now time.Time) []reply
		// samples are the broker_mint_attempts_total samples the mint serves, each after the
		// series' type and app labels; the installations listing's ok is attempt 1's.
		samples []string
		tokens  int
		class   string
		rate    []string
		nonRate []string
	}{
		{"a permission 403 with none remaining", func(now time.Time) []reply {
			refused := answer(http.StatusForbidden, noneLeft(now), permission)
			return []reply{installed, refused, refused, refused}
		}, []string{`outcome="refused",attempt="1"} 1`, `outcome="rate_limited",attempt="1"} 0`, `outcome="ok",attempt="1"} 1`}, 1, "refused", nil, []string{"permission"}},
		{"a permission 403 naming a wait", func(time.Time) []reply {
			refused := answer(http.StatusForbidden, waitASecond, permission)
			return []reply{installed, refused, refused, refused}
		}, []string{`outcome="refused",attempt="1"} 1`, `outcome="rate_limited",attempt="1"} 0`, `outcome="ok",attempt="1"} 1`}, 1, "refused", nil, []string{"permission"}},
		{"a primary 403, then a token", func(now time.Time) []reply {
			return []reply{installed, answer(http.StatusForbidden, noneLeft(now), `{"message":"API rate limit exceeded for installation ID 7."}`), tokenMinted}
		}, []string{`outcome="rate_limited",attempt="1"} 1`, `outcome="ok",attempt="2"} 1`}, 2, "", []string{"primary"}, nil},
		{"a secondary 403, then a token", func(time.Time) []reply {
			return []reply{installed, answer(http.StatusForbidden, waitASecond,
				`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`), tokenMinted}
		}, []string{`outcome="rate_limited",attempt="1"} 1`, `outcome="ok",attempt="2"} 1`}, 2, "", []string{"secondary"}, nil},
		{"a 403 of GitHub's abuse wording that names no wait", func(time.Time) []reply {
			refused := answer(http.StatusForbidden, http.Header{},
				`{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}`)
			return []reply{installed, refused, refused, refused}
		}, []string{`outcome="refused",attempt="1"} 1`, `outcome="rate_limited",attempt="1"} 0`, `outcome="ok",attempt="1"} 1`}, 1, "refused", []string{"secondary"}, nil},
		{"a 403 of GitHub's hyphenated secondary wording that names no wait", func(time.Time) []reply {
			refused := answer(http.StatusForbidden, http.Header{},
				`{"message":"You have exceeded a secondary rate-limit. Please wait a few minutes before you try again."}`)
			return []reply{installed, refused, refused, refused}
		}, []string{`outcome="refused",attempt="1"} 1`, `outcome="rate_limited",attempt="1"} 0`, `outcome="ok",attempt="1"} 1`}, 1, "refused", []string{"secondary"}, nil},
		{"a 429 that names nothing", func(time.Time) []reply {
			return []reply{installed, answer(http.StatusTooManyRequests, http.Header{}, `{"message":"no"}`)}
		}, []string{`outcome="rate_limited",attempt="1"} 1`}, 1, "upstream", []string{"unclassified"}, nil},
		{"a 422 with none remaining, then a token", func(now time.Time) []reply {
			return []reply{installed, answer(http.StatusUnprocessableEntity, noneLeft(now), `{"message":"Validation Failed"}`), tokenMinted}
		}, []string{`outcome="rate_limited",attempt="1"} 1`, `outcome="ok",attempt="2"} 1`}, 2, "", []string{"primary"}, nil},
		{"a 422 of a validation failure", func(time.Time) []reply {
			refused := answer(http.StatusUnprocessableEntity, http.Header{"X-Ratelimit-Remaining": {"4000"}}, validation)
			return []reply{installed, refused, refused, refused}
		}, []string{`outcome="refused",attempt="1"} 1`, `outcome="rate_limited",attempt="1"} 0`, `outcome="ok",attempt="1"} 1`}, 1, "narrowing", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
			retry, clock, registry := testRetry(atTheTop)
			up := newScripted(t, tc.replies(clock.Now())...)
			minted, err := secrets.GitHubApp{Base: up.server.URL, HTTP: up.server.Client(), Retry: retry}.
				Mint(t.Context(), secrets.MintRequest{Type: "github-app", Value: value, GitHub: readScope("acme")})
			samples := attemptSamples(registry)
			for _, labels := range tc.samples {
				if want := `broker_mint_attempts_total{type="github-app",app="1",` + labels; !strings.Contains(samples, want+"\n") {
					t.Errorf("the attempts counter holds\n%s\nwant the sample %s", samples, want)
				}
			}
			if tokens := len(up.tokenRequests()); tokens != tc.tokens {
				t.Errorf("the mint made %d token requests; want %d", tokens, tc.tokens)
			}
			if got := secrets.MintErrorClass(err); tc.class == "" && (err != nil || !strings.Contains(minted.Value, "token-7")) ||
				tc.class != "" && (got != tc.class || secrets.MintAttempts(err) != 1) {
				t.Errorf("Mint = %q, %v (class %s, %d attempts); want class %q at one attempt, or acme's token for none", minted.Value, err, got, secrets.MintAttempts(err), tc.class)
			}
			var rate, nonRate []string
			for _, line := range logtest.JSONLines(t, logs.String()) {
				switch line["msg"] {
				case githubrate.QuotaRefusalMsg:
					rate = append(rate, fmt.Sprint(line["class"]))
				case githubrate.QuotaNonRateRefusalMsg:
					nonRate = append(nonRate, fmt.Sprint(line["kind"]))
				case githubrate.QuotaInspectionGapMsg:
					t.Errorf("the broker wrote %v; want no inspection gap for a body it read whole", line)
				}
			}
			if !slices.Equal(rate, tc.rate) || !slices.Equal(nonRate, tc.nonRate) {
				t.Errorf("the broker wrote rate refusal lines of class %v and non-rate refusal lines of kind %v; want %v and %v", rate, nonRate, tc.rate, tc.nonRate)
			}
		})
	}

	t.Run("Google's answers keep Google's rule", func(t *testing.T) {
		for _, row := range []struct {
			name           string
			header         http.Header
			outcome, class string
		}{
			{"a 403 with none remaining", http.Header{"X-Ratelimit-Remaining": {"0"}}, "rate_limited", "upstream"},
			{"a 403 naming a wait", waitASecond, "refused", "refused"},
		} {
			t.Run(row.name, func(t *testing.T) {
				retry, _, registry := testRetry(atTheTop)
				up := newScripted(t, reply{status: http.StatusForbidden, header: row.header, body: `{"error":"access_denied"}`})
				_, err := secrets.GoogleLogin{TokenURL: up.server.URL, HTTP: up.server.Client(), Retry: retry}.
					Mint(t.Context(), secrets.MintRequest{Type: "google-login", Value: googleLoginValue()})
				sample := `broker_mint_attempts_total{type="google-login",outcome="` + row.outcome + `",attempt="1"} 1`
				if samples := attemptSamples(registry); !strings.Contains(samples, sample+"\n") {
					t.Errorf("the attempts counter holds\n%s\nwant the sample %s", samples, sample)
				}
				if len(up.requests()) != 1 || secrets.MintErrorClass(err) != row.class || secrets.MintAttempts(err) != 1 {
					t.Errorf("Mint = %v (class %s) after %d requests; want class %s at one attempt", err, secrets.MintErrorClass(err), len(up.requests()), row.class)
				}
			})
		}
	})

	t.Run("the Kubernetes API's answers keep its rule", func(t *testing.T) {
		body := []byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"API rate limit exceeded","code":403}`)
		for _, row := range []struct {
			name    string
			status  int
			header  http.Header
			limited bool
		}{
			{"a 403 with none remaining and a wait", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"1"}}, false},
			{"a 429", http.StatusTooManyRequests, nil, true},
		} {
			if got := secrets.MintRateLimitedForTest("Kubernetes", row.status, row.header, body); got != row.limited {
				t.Errorf("the mint reads the Kubernetes API's %s as a rate limit: %t; want %t", row.name, got, row.limited)
			}
		}
	})
}

// TestTheBrokersRefusalLineNamesTheMomentGitHubsAnswerArrived: GitHub's refusal of a call the
// broker makes arrives a second before an hour ends, and its body ends after it. The call's
// github_quota_refusal line names the moment the answer's headers arrived, as Dispatch's counter
// does, not the moment the broker read the body to its end, so the refusal counts in the hour
// GitHub gave it in: for a call of a mint, here Metadata's installations listing, and for a scope
// token's check. The named revert: secrets-refusal-at-the-end-of-its-body.
func TestTheBrokersRefusalLineNamesTheMomentGitHubsAnswerArrived(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "1", key)
	arrived := time.Date(2026, 11, 14, 12, 59, 59, 0, time.UTC)
	for _, tc := range []struct {
		name string
		call func(context.Context, secrets.GitHubApp)
	}{
		{"Metadata's installations listing", func(ctx context.Context, app secrets.GitHubApp) {
			_, _ = app.Metadata(ctx, secrets.MintRequest{Type: "github-app", Value: value, GitHub: readScope("acme")})
		}},
		{"a scope token's check", func(ctx context.Context, app secrets.GitHubApp) {
			_, _ = app.TokenLive(ctx, "token-7", 7, "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var now atomic.Int64
			now.Store(arrived.UnixNano())
			// headers is set once GitHub's headers are on their way, and asked is closed at the
			// broker's first read of its clock after that: the read that stamps the refusal.
			var headers atomic.Bool
			asked := make(chan struct{})
			var once sync.Once
			clock := func() time.Time {
				at := time.Unix(0, now.Load()).UTC()
				if headers.Load() {
					once.Do(func() { close(asked) })
				}
				return at
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Ratelimit-Resource", "core")
				w.WriteHeader(http.StatusForbidden)
				headers.Store(true)
				_ = http.NewResponseController(w).Flush()
				select {
				case <-asked:
				case <-time.After(2 * time.Second):
				}
				now.Store(arrived.Add(2 * time.Second).UnixNano())
				_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
			}))
			t.Cleanup(server.Close)
			var logs logtest.Buffer
			retry, _, _ := testRetry(atTheTop)
			tc.call(t.Context(), secrets.GitHubApp{Base: server.URL, HTTP: server.Client(), Retry: retry, Now: clock, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
			refusals := 0
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] != githubrate.QuotaRefusalMsg {
					continue
				}
				refusals++
				if line["observed_timestamp_seconds"] != float64(arrived.Unix()) || line["class"] != "secondary" {
					t.Errorf("the broker wrote the refusal line %v; want a secondary refusal observed at %d, when its headers arrived", line, arrived.Unix())
				}
			}
			if refusals != 1 {
				t.Fatalf("the broker wrote %d refusal lines; want one:\n%s", refusals, logs.String())
			}
		})
	}
}

func TestGitHubAppMintLeavesOutAnAccountItsScopeDoesNotName(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "account": map[string]string{"login": "Acme-Org"}, "permissions": listedHolding},
				{"id": 2, "account": map[string]string{"login": "outsider"}, "permissions": listedHolding},
				{"id": 3, "account": map[string]string{"login": "ada"}, "permissions": listedHolding},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			asked = append(asked, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("token-"+r.URL.Path, "2026-10-23T13:00:00Z"))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	app := secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}

	value, err := app.Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "acme-org", "ada"))
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(value.Value), &got); err != nil {
		t.Fatalf("Mint output: %v", err)
	}
	if _, ok := got.Installations["outsider"]; ok || len(got.Installations) != 2 {
		t.Fatalf("Mint installations = %v, want Acme-Org and ada only", got.Installations)
	}
	if _, ok := got.Installations["Acme-Org"]; !ok {
		t.Fatalf("Mint installations = %v, want Acme-Org matched without regard to case", got.Installations)
	}
	if len(asked) != 2 || slices.Contains(asked, "/app/installations/2/access_tokens") {
		t.Fatalf("token requests = %v, want none for the outsider's installation", asked)
	}

	_, err = app.Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "nobody-installed"))
	if secrets.MintErrorClass(err) != "refused" || !errors.Is(err, secrets.ErrMintNoInstallation) || !strings.Contains(err.Error(), "nobody-installed") {
		t.Fatalf("Mint with no installation on the scope's account = %v, want refused as the App with no installation, naming the account", err)
	}
	_, err = app.Mint(t.Context(), mintFor(githubAppValue(t, "123456", key)))
	if secrets.MintErrorClass(err) != "refused" {
		t.Fatalf("Mint for a scope naming no account = %v, want refused", err)
	}
}

func TestGitHubAppMintSkipsAnInstallationThatNamesNoAccount(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "account": map[string]string{}, "permissions": listedHolding},
				{"id": 2, "account": map[string]string{"login": "ada"}, "permissions": listedHolding},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			asked = append(asked, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("token-"+r.URL.Path, "2026-10-23T13:00:00Z"))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	value, err := (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "ada"))
	if err != nil {
		t.Fatalf("Mint beside an installation that names no account: %v", err)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(value.Value), &got); err != nil {
		t.Fatalf("Mint output: %v", err)
	}
	if _, ok := got.Installations["ada"]; !ok || len(got.Installations) != 1 {
		t.Fatalf("Mint installations = %v, want ada alone", got.Installations)
	}
	if !slices.Equal(asked, []string{"/app/installations/2/access_tokens"}) {
		t.Fatalf("token requests = %v, want ada's alone", asked)
	}
}

func TestGitHubAppMintSkipsAnInstallationWithNoID(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_, _ = w.Write([]byte(`[{"account":{"login":"ada"},"permissions":{"contents":"read"}},{"id":null,"account":{"login":"ada"},"permissions":{"contents":"read"}},{"id":0,"account":{"login":"ada"},"permissions":{"contents":"read"}},{"id":-3,"account":{"login":"ada"},"permissions":{"contents":"read"}},{"id":2,"account":{"login":"ada"},"permissions":{"contents":"read"}}]`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			asked = append(asked, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("token-"+r.URL.Path, "2026-10-23T13:00:00Z"))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	value, err := (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "ada"))
	if err != nil {
		t.Fatalf("Mint beside installations with no id: %v", err)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(value.Value), &got); err != nil {
		t.Fatalf("Mint output: %v", err)
	}
	if installation, ok := got.Installations["ada"]; !ok || installation.InstallationID != 2 || len(got.Installations) != 1 {
		t.Fatalf("Mint installations = %v, want ada's installation 2 alone", got.Installations)
	}
	if !slices.Equal(asked, []string{"/app/installations/2/access_tokens"}) {
		t.Fatalf("token requests = %v, want installation 2's alone", asked)
	}
}

func TestGitHubAppMintReportsTheEarliestInstallationExpiry(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	expiries := map[string]string{"acme": "2026-10-23T14:00:00Z", "ada": "2026-10-23T13:00:00Z", "zed": "2026-10-23T15:00:00Z"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": listedHolding},
				{"id": 2, "account": map[string]string{"login": "ada"}, "permissions": listedHolding},
				{"id": 3, "account": map[string]string{"login": "zed"}, "permissions": listedHolding},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			owner := map[string]string{"1": "acme", "2": "ada", "3": "zed"}[strings.Split(r.URL.Path, "/")[3]]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("token-"+owner, expiries[owner]))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	minted, err := (secrets.GitHubApp{Base: server.URL, HTTP: server.Client()}).
		Mint(t.Context(), mintFor(githubAppValue(t, "123456", key), "acme", "ada", "zed"))
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(minted.Value), &got); err != nil {
		t.Fatalf("Mint output: %v", err)
	}
	if len(got.Installations) != 3 {
		t.Fatalf("Mint installations = %v, want all three", got.Installations)
	}
	want := time.Date(2026, 10, 23, 13, 0, 0, 0, time.UTC)
	if !minted.Expires.Equal(want) {
		t.Fatalf("Mint's expiry = %v, want ada's %v, the earliest of the three", minted.Expires, want)
	}
}
