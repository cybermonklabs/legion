package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	cipherstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

var userCodePattern = regexp.MustCompile(`^[0-9A-Z]{4}-[0-9A-Z]{4}$`)

type fixture struct {
	url      string
	dsn      string
	pool     *pgxpool.Pool
	provider *oauth.Provider
	store    *oauthstore.Store
	enrolled *enroll.Service

	mu        sync.Mutex
	userCodes []string
	sawTx     bool
	refuse    error
	before    error
	grants    []oauth2.GrantType
	extras    []map[string]any
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWith(t, func(*oauth.Config) {})
}

func newFixtureWith(t *testing.T, adjust func(*oauth.Config)) *fixture {
	t.Helper()
	return newFixtureOn(t, storetest.URL(t), adjust)
}

func newFixtureOn(t *testing.T, dsn string, adjust func(*oauth.Config)) *fixture {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	enrolled, err := enroll.New(&enroll.Service{Store: &cipherstore.Store{Pool: pool}}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	store := oauthstore.New(pool)
	store.Reused = enrolled.RevokeReusedCredential
	_, err = store.Secret(context.Background())
	if err != nil {
		t.Fatalf("Secret: %v", err)
	}
	cfg := oauth.Config{
		DeviceLifetime:  15 * time.Minute,
		AccessLifetime:  15 * time.Minute,
		RefreshLifetime: time.Hour,
		ProofSkew:       time.Minute,
		VerificationURL: "https://dispatch.example/credentials/machine",
		Exchange:        oauth.ExchangeConfig{Registry: identities{}.registry(t)},
		Paths:           oauth.PathSettings{ListDiffers: new(listQuestion).ask},
	}
	adjust(&cfg)
	provider, err := oauth.New(cfg, store)
	if err != nil {
		t.Fatalf("oauth.New: %v", err)
	}
	f := &fixture{dsn: dsn, pool: pool, provider: provider, store: store, enrolled: enrolled}
	hooks := oauth.TokenHooks{
		Before: func(_ context.Context, _ oauth2.GrantType, _ map[string]any) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.before
		},
		After: func(_ context.Context, grant oauth2.GrantType, extra map[string]any) (map[string]any, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.grants = append(f.grants, grant)
			f.extras = append(f.extras, extra)
			return map[string]any{"credential_id": extra["credential_id"]}, nil
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /device_authorization", func(w http.ResponseWriter, r *http.Request) {
		provider.DeviceAuthorize(w, r, provider.VerificationURL(), func(ctx context.Context, _ url.Values, userCode string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			_, f.sawTx = oauthstore.TxFrom(ctx)
			f.userCodes = append(f.userCodes, userCode)
			return f.refuse
		})
	})
	for _, path := range []string{"/token", cipherclient.TokenPath} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			provider.Token(w, r, hooks)
		})
	}
	mux.HandleFunc("POST /actor-bindings/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		provider.RenewActorBinding(w, r, f.url+r.URL.Path, r.PathValue("id"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fixture) post(t *testing.T, path string, form url.Values, key *ecdsa.PrivateKey) (int, http.Header, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.url+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if key != nil {
		req.Header.Set("DPoP", dpopProof(t, key, f.url+path))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode %s answer: %v", path, err)
	}
	return resp.StatusCode, resp.Header, body
}

func dpopProof(t *testing.T, key *ecdsa.PrivateKey, htu string) string {
	t.Helper()
	return dpopProofAt(t, key, htu, time.Now())
}

func dpopProofAt(t *testing.T, key *ecdsa.PrivateKey, htu string, iat time.Time) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"jti": uuid.NewString(), "htm": http.MethodPost, "htu": htu, "iat": iat.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func thumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return jkt
}

func (f *fixture) authorize(t *testing.T, key *ecdsa.PrivateKey) (deviceCode, userCode string) {
	t.Helper()
	status, _, body := f.post(t, "/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {thumbprint(t, key)},
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("device authorization = %d %v, want 200", status, body)
	}
	deviceCode, _ = body["device_code"].(string)
	userCode, _ = body["user_code"].(string)
	return deviceCode, userCode
}

func (f *fixture) poll(t *testing.T, deviceCode string, key *ecdsa.PrivateKey) (int, map[string]any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `update oauth_device_codes set request = request - 'last_checked'`); err != nil {
		t.Fatalf("clear last poll: %v", err)
	}
	status, _, body := f.post(t, "/token", url.Values{
		"grant_type": {deviceGrant}, "device_code": {deviceCode}, "client_id": {oauthwire.ClientID},
	}, key)
	return status, body
}

func (f *fixture) refresh(t *testing.T, refreshToken string, key *ecdsa.PrivateKey) (int, map[string]any) {
	t.Helper()
	status, _, body := f.post(t, "/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "client_id": {oauthwire.ClientID},
	}, key)
	return status, body
}

func (f *fixture) newCredential(t *testing.T) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := f.pool.Exec(context.Background(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host', $2, '{}'::jsonb, now() + interval '30 days')`, id, "thumbprint-"+id); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	return id
}

func (f *fixture) newSignInCredential(t *testing.T, scopes []string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := f.pool.Exec(context.Background(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at, dispatch_scopes)
		values ($1, 'ada@example.com', 'example-host', $2, '{}'::jsonb, now() + interval '30 days', $3)`, id, "thumbprint-"+id, scopes); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	return id
}

func (f *fixture) login(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(context.Background(), userCode, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	if status != http.StatusOK {
		t.Fatalf("token = %d %v, want 200", status, body)
	}
	refreshToken, _ := body["refresh_token"].(string)
	if refreshToken == "" {
		t.Fatalf("token answer %v has no refresh_token", body)
	}
	return refreshToken
}

func (f *fixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestDeviceAuthorizationOmitsTheCompleteURI(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	status, header, body := f.post(t, "/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {thumbprint(t, newKey(t))},
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("device authorization = %d %v, want 200", status, body)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if code, _ := body["device_code"].(string); code == "" {
		t.Errorf("device_code missing from %v", body)
	}
	userCode, _ := body["user_code"].(string)
	if !userCodePattern.MatchString(userCode) {
		t.Errorf("user_code = %q, want XXXX-XXXX", userCode)
	}
	if got := body["verification_uri"]; got != "https://dispatch.example/credentials/machine" {
		t.Errorf("verification_uri = %v", got)
	}
	if got := body["interval"]; got != float64(5) {
		t.Errorf("interval = %v, want 5", got)
	}
	if _, ok := body["verification_uri_complete"]; ok {
		t.Errorf("answer carries verification_uri_complete: %v", body)
	}
	if len(f.userCodes) != 1 || f.userCodes[0] != userCode || !f.sawTx {
		t.Errorf("onRequest saw codes %v (in a transaction: %v), want [%s] in one", f.userCodes, f.sawTx, userCode)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedDeviceRequestStoresNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const explanation = "the request object does not verify"
	f.refuse = &oauth.Refusal{Status: http.StatusBadRequest, Code: "REQUEST_INVALID", Message: explanation}
	status, headers, body := f.post(t, "/device_authorization", url.Values{"client_id": {oauthwire.ClientID}, "scope": {"machine"}}, nil)
	if status != http.StatusBadRequest || len(body) != 3 || body["error"] != "invalid_request" ||
		body["code"] != "REQUEST_INVALID" || body["error_description"] != "REQUEST_INVALID: "+explanation {
		t.Fatalf("refused request = %d %v, want 400 with only error=invalid_request, code=REQUEST_INVALID, and error_description=%q", status, body, "REQUEST_INVALID: "+explanation)
	}
	if got := headers.Get("Content-Type"); got != "application/json" {
		t.Errorf("refusal Content-Type = %q, want application/json", got)
	}
	if n := f.count(t, "oauth_device_codes"); n != 0 {
		t.Fatalf("%d device codes stored, want none", n)
	}

	f.refuse = errors.New("the database is down")
	if status, _, body := f.post(t, "/device_authorization", url.Values{"client_id": {oauthwire.ClientID}}, nil); status != http.StatusInternalServerError || body["error"] != "server_error" {
		t.Fatalf("an unknown onRequest error = %d %v, want 500 server_error", status, body)
	}
	if n := f.count(t, "oauth_device_codes"); n != 0 {
		t.Fatalf("%d device codes stored after an unknown error, want none", n)
	}
}

// If this test fails because it is brittle, delete it.
func TestARateLimitRefusalNamesItsRetryAfter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.refuse = &oauth.Refusal{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many", RetryAfter: 30}
	status, header, body := f.post(t, "/device_authorization", url.Values{"client_id": {oauthwire.ClientID}}, nil)
	if status != http.StatusTooManyRequests || header.Get("Retry-After") != "30" || body["error_description"] != "RATE_LIMITED: too many" {
		t.Fatalf("rate-limited request = %d Retry-After=%q %v", status, header.Get("Retry-After"), body)
	}
}

func TestTheTokenEndpointWaitsUntilTheCodeIsApproved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	if status, body := f.poll(t, deviceCode, key); status != http.StatusBadRequest || body["error"] != "authorization_pending" {
		t.Fatalf("poll before approval = %d %v, want authorization_pending", status, body)
	}
	credentialID := f.newCredential(t)
	typed := strings.ToLower(strings.Replace(userCode, "-", " ", 1))
	if err := f.provider.ApproveDevice(context.Background(), typed, true, oauthwire.Claims{CredentialID: credentialID}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	if status != http.StatusOK {
		t.Fatalf("poll after approval = %d %v, want 200", status, body)
	}
	if body["token_type"] != "DPoP" || body["access_token"] == nil || body["refresh_token"] == nil {
		t.Fatalf("token answer = %v, want a DPoP access token and a refresh token", body)
	}
	if body["credential_id"] != credentialID {
		t.Errorf("token answer credential_id = %v, want After's %s", body["credential_id"], credentialID)
	}
	if len(f.grants) != 1 || f.grants[0] != deviceGrant || f.extras[0]["credential_id"] != credentialID {
		t.Fatalf("After saw grants %v extras %v, want one device_code grant naming %s", f.grants, f.extras, credentialID)
	}
	if status, body := f.poll(t, deviceCode, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("second exchange = %d %v, want invalid_grant", status, body)
	}
}

func TestAPollThatReadThePendingCodeBeforeTheApprovalKeepsTheApproval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	ctx := context.Background()
	store := oauthstore.New(f.pool)
	var signature string
	if err := f.pool.QueryRow(ctx, `select signature from oauth_device_codes`).Scan(&signature); err != nil {
		t.Fatal(err)
	}
	pending, err := store.GetDeviceCodeSession(ctx, signature, nil)
	if err != nil {
		t.Fatalf("read the pending code: %v", err)
	}
	if err := f.provider.ApproveDevice(ctx, userCode, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	pending.SetLastChecked(time.Now())
	if err := store.UpdateDeviceCodeSession(ctx, signature, pending); err != nil {
		t.Fatalf("the poll's late write: %v", err)
	}
	if status, body := f.poll(t, deviceCode, key); status != http.StatusOK {
		t.Fatalf("poll after the late write = %d %v, want 200", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenRequestsDPoPSkewIsTheBrokersProofSkew(t *testing.T) {
	t.Parallel()
	f := newFixtureWith(t, func(c *oauth.Config) { c.ProofSkew = time.Minute })
	key := newKey(t)
	first := f.login(t, key)
	post := func(refreshToken string, iat time.Time) (int, map[string]any) {
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "client_id": {oauthwire.ClientID}}
		req, err := http.NewRequest(http.MethodPost, f.url+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("DPoP", dpopProofAt(t, key, f.url+"/token", iat))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body
	}
	status, body := post(first, time.Now().Add(15*time.Second))
	if status != http.StatusOK {
		t.Fatalf("refresh with a proof 15 s ahead under a 60 s skew = %d %v, want 200", status, body)
	}
	next, _ := body["refresh_token"].(string)
	if status, body := post(next, time.Now().Add(-90*time.Second)); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("refresh with a proof 90 s old under a 60 s skew = %d %v, want invalid_dpop_proof", status, body)
	}
	if status, body := post(next, time.Now().Add(3*time.Minute)); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("refresh with a proof 3 minutes ahead under a 60 s skew = %d %v, want invalid_dpop_proof", status, body)
	}
}

func TestDeviceAndRefreshAccessExpiryUsesTheSelectedClock(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	f := newFixtureWith(t, func(c *oauth.Config) {
		c.AccessLifetime = 20 * time.Second
		c.AccessTokenNow, c.IntrospectionNow = selected.Now, selected.Now
	})
	key := newKey(t)
	device, user := f.authorize(t, key)
	if err := f.provider.ApproveDevice(t.Context(), user, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatal(err)
	}
	status, body := f.poll(t, device, key)
	first := accessTokenOf(t, status, body)
	f.requireAccessExpiry(t, first, body, selected.Now().Add(20*time.Second), 20)
	refresh, _ := body["refresh_token"].(string)
	_, signature, _ := strings.Cut(refresh, ".")
	request, err := f.store.GetRefreshTokenSession(t.Context(), signature, &oauth2.DefaultSession{})
	if err != nil {
		t.Fatal(err)
	}
	if expires := request.GetSession().GetExpiresAt(oauth2.RefreshToken); !expires.Before(selected.Now()) || !expires.After(time.Now()) {
		t.Fatalf("refresh expiry = %s, want the unchanged real-time hour, before selected access time %s", expires, selected.Now())
	}
	selected.Advance(10 * time.Second)
	status, body = f.refresh(t, refresh, key)
	next := accessTokenOf(t, status, body)
	f.requireAccessExpiry(t, next, body, selected.Now().Add(20*time.Second), 20)
}

func (f *fixture) requireAccessExpiry(t *testing.T, token string, body map[string]any, want time.Time, seconds float64) {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	var column time.Time
	var raw []byte
	if err := f.pool.QueryRow(t.Context(), `select expires_at, request from oauth_access_tokens where signature = $1`, signature).Scan(&column, &raw); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Session struct {
			ExpiresAt map[string]time.Time `json:"expires_at"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if !column.Equal(want) || !stored.Session.ExpiresAt["access_token"].Equal(want) {
		t.Fatalf("stored expiry column=%s, session=%s, want %s", column, stored.Session.ExpiresAt["access_token"], want)
	}
	if body["expires_in"] != seconds {
		t.Fatalf("expires_in = %v, want %v", body["expires_in"], seconds)
	}
	answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
	if err != nil || !answer.Active || answer.ExpiresAt != want.Unix() {
		t.Fatalf("introspection = %+v, %v, want active with exp %d", answer, err, want.Unix())
	}
}

func TestDefaultAndRealAccessClocksIssueEquivalentLifetimes(t *testing.T) {
	t.Parallel()
	for _, controlled := range []bool{false, true} {
		t.Run(fmt.Sprintf("controlled=%t", controlled), func(t *testing.T) {
			f := newExchangeFixture(t, func(c *oauth.Config) {
				c.AccessLifetime = time.Hour
				if controlled {
					c.AccessTokenNow, c.IntrospectionNow = time.Now, time.Now
					c.Exchange.Clock = clocktest.WithNow(clock.Real(), time.Now)
				}
			})
			key := newKey(t)
			check := func(status int, body map[string]any, sent time.Time) {
				t.Helper()
				received := time.Now()
				token := accessTokenOf(t, status, body)
				expiry := f.storedExpiry(t, token)
				if expiry.Before(sent.Add(time.Hour-time.Second)) || expiry.After(received.Add(time.Hour)) {
					t.Fatalf("stored expiry %s outside the real-time one-hour issuance window [%s, %s]", expiry, sent, received)
				}
				seconds, ok := body["expires_in"].(float64)
				if !ok {
					t.Fatalf("expires_in = %v, want a numeric duration", body["expires_in"])
				}
				lifetime := time.Duration(seconds) * time.Second
				if expiry.Before(sent.Add(lifetime)) || !expiry.Before(received.Add(lifetime+time.Second)) {
					t.Fatalf("expires_in %v disagrees with stored expiry %s for request [%s, %s]", seconds, expiry, sent, received)
				}
				answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
				if err != nil || !answer.Active || answer.ExpiresAt != expiry.Unix() {
					t.Fatalf("introspection = %+v, %v, want active with stored expiry %d", answer, err, expiry.Unix())
				}
			}
			device, user := f.authorize(t, key)
			if err := f.provider.ApproveDevice(t.Context(), user, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
				t.Fatal(err)
			}
			sent := time.Now()
			status, deviceBody := f.poll(t, device, key)
			check(status, deviceBody, sent)
			refresh, _ := deviceBody["refresh_token"].(string)
			sent = time.Now()
			status, refreshBody := f.refresh(t, refresh, key)
			check(status, refreshBody, sent)
			sent = time.Now()
			status, exchangeBody := f.exchange(t, f.readPodForm(t), key)
			check(status, exchangeBody, sent)
		})
	}
}

func TestMovingTheAccessClockDoesNotMoveDPoPProofTime(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second))
	f := newFixtureWith(t, func(c *oauth.Config) {
		c.AccessTokenNow, c.IntrospectionNow = selected.Now, selected.Now
	})
	key := newKey(t)
	refresh := f.login(t, key)
	selected.Advance(2 * time.Hour)
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID}}
	post := func(at time.Time) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.url+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("DPoP", dpopProofAt(t, key, f.url+"/token", at))
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	if status, body := post(selected.Now()); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("proof at access time = %d %v, want invalid_dpop_proof against real proof time", status, body)
	}
	status, body := post(time.Now())
	token := accessTokenOf(t, status, body)
	f.requireAccessExpiry(t, token, body, selected.Now().Add(15*time.Minute), 900)
}

func TestADeniedCodeAnswersAccessDenied(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(context.Background(), userCode, false, oauthwire.Claims{}); err != nil {
		t.Fatalf("ApproveDevice(deny): %v", err)
	}
	if status, body := f.poll(t, deviceCode, key); status == http.StatusOK || body["error"] != "access_denied" {
		t.Fatalf("poll after denial = %d %v, want access_denied", status, body)
	}
}

func TestApprovingAnUnknownCodeIsNotFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := f.provider.ApproveDevice(context.Background(), "ABCD-EFGH", true, oauthwire.Claims{}); !errors.Is(err, oauth2.ErrNotFound) {
		t.Fatalf("ApproveDevice(unknown) = %v, want oauth2.ErrNotFound", err)
	}
}

func TestTheTokenEndpointRefusesAProofFromAnotherKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	keyA, keyB := newKey(t), newKey(t)
	deviceCode, userCode := f.authorize(t, keyA)
	if err := f.provider.ApproveDevice(context.Background(), userCode, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	if status, body := f.poll(t, deviceCode, keyB); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("poll with another key = %d %v, want invalid_dpop_proof", status, body)
	}
	if status, body := f.poll(t, deviceCode, nil); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("poll with no proof = %d %v, want invalid_dpop_proof", status, body)
	}
	if status, body := f.poll(t, deviceCode, keyA); status != http.StatusOK {
		t.Fatalf("poll with the named key = %d %v, want 200", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefreshRotatesAndTheOldTokenIsRefusedAfterItsGrace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	first := f.login(t, key)

	status, body := f.refresh(t, first, key)
	second, _ := body["refresh_token"].(string)
	if status != http.StatusOK || second == "" || second == first || body["token_type"] != "DPoP" {
		t.Fatalf("refresh = %d %v, want a new DPoP-bound pair", status, body)
	}
	if len(f.grants) != 2 || f.grants[1] != "refresh_token" || f.extras[1]["credential_id"] == nil {
		t.Fatalf("After saw grants %v extras %v, want the refresh with the login's credential", f.grants, f.extras)
	}
	if status, body := f.refresh(t, second, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("refresh with another key = %d %v, want invalid_dpop_proof", status, body)
	}
	status, body = f.refresh(t, second, key)
	if third, _ := body["refresh_token"].(string); status != http.StatusOK || third == "" || third == second {
		t.Fatalf("refresh of the rotated token = %d %v, want a new pair", status, body)
	}

	if _, err := f.pool.Exec(context.Background(), `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where grace_until is not null`); err != nil {
		t.Fatalf("end the grace: %v", err)
	}
	if status, body := f.refresh(t, first, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("the first token after its grace = %d %v, want invalid_grant", status, body)
	}
}

func (f *fixture) shiftGrace(t *testing.T, elapsed time.Duration) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `update oauth_refresh_tokens set grace_until = grace_until - make_interval(secs => $1) where grace_until is not null`, elapsed.Seconds()); err != nil {
		t.Fatalf("shift the grace: %v", err)
	}
}

func TestALostRefreshAnswerRetriedTwoMinutesLaterKeepsTheLogin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	first := f.login(t, key)
	if status, body := f.refresh(t, first, key); status != http.StatusOK {
		t.Fatalf("refresh whose answer is lost = %d %v", status, body)
	}
	f.shiftGrace(t, 2*time.Minute)
	status, body := f.refresh(t, first, key)
	retried, _ := body["refresh_token"].(string)
	if status != http.StatusOK || retried == "" {
		t.Fatalf("retry at +2 min = %d %v, want a new pair", status, body)
	}
	if status, body := f.refresh(t, retried, key); status != http.StatusOK {
		t.Fatalf("refresh of the retried answer's token = %d %v, want 200", status, body)
	}
	f.shiftGrace(t, 4*time.Minute)
	if status, body := f.refresh(t, first, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("the first token past its five minutes = %d %v, want invalid_grant", status, body)
	}
}

func TestTwoRedemptionsWithinTheGraceLeaveOneBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	first := f.login(t, key)
	_, body := f.refresh(t, first, key)
	earlier, _ := body["refresh_token"].(string)
	_, body = f.refresh(t, first, key)
	later, _ := body["refresh_token"].(string)
	if earlier == "" || later == "" || earlier == later {
		t.Fatalf("two redemptions answered %q and %q, want two tokens", earlier, later)
	}
	var live int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from oauth_refresh_tokens where active and grace_until is null`).Scan(&live); err != nil || live != 1 {
		t.Fatalf("unrotated live refresh tokens = %d (%v), want 1", live, err)
	}
	status, body := f.refresh(t, later, key)
	next, _ := body["refresh_token"].(string)
	if status != http.StatusOK || next == "" {
		t.Fatalf("refresh of the later branch = %d %v, want 200", status, body)
	}
	if status, body := f.refresh(t, earlier, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("refresh of the earlier branch = %d %v, want invalid_grant", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestReusingARotatedTokenEndsTheLogin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	first := f.login(t, key)
	_, body := f.refresh(t, first, key)
	second, _ := body["refresh_token"].(string)
	if second == "" {
		t.Fatalf("refresh answer %v has no refresh_token", body)
	}
	if _, err := f.pool.Exec(context.Background(), `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where grace_until is not null`); err != nil {
		t.Fatalf("end the grace: %v", err)
	}
	if status, body := f.refresh(t, first, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("reusing the rotated token = %d %v, want invalid_grant", status, body)
	}
	if status, body := f.refresh(t, second, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("the newest token after a reuse = %d %v, want invalid_grant", status, body)
	}
}

func TestReusingARotatedTokenEndsTheLoginAfterASweep(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	first := f.login(t, key)
	_, body := f.refresh(t, first, key)
	second, _ := body["refresh_token"].(string)
	if second == "" {
		t.Fatalf("refresh answer %v has no refresh_token", body)
	}
	if _, err := f.pool.Exec(context.Background(), `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where grace_until is not null`); err != nil {
		t.Fatalf("end the grace: %v", err)
	}
	if err := oauthstore.New(f.pool).Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if status, body := f.refresh(t, first, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("reusing the rotated token after a sweep = %d %v, want invalid_grant", status, body)
	}
	if status, body := f.refresh(t, second, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("the newest token after a reuse = %d %v, want invalid_grant", status, body)
	}
}

func TestBeforeCanRefuse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	refreshToken := f.login(t, key)
	access, refresh := f.count(t, "oauth_access_tokens"), f.count(t, "oauth_refresh_tokens")
	f.before = fmt.Errorf("the credential is revoked: %w", oauth.ErrLoginEnded)
	if status, body := f.refresh(t, refreshToken, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("refused refresh = %d %v, want invalid_grant", status, body)
	}
	if a, r := f.count(t, "oauth_access_tokens"), f.count(t, "oauth_refresh_tokens"); a != access || r != refresh {
		t.Fatalf("after a refused refresh: %d access and %d refresh tokens, want %d and %d", a, r, access, refresh)
	}
	if len(f.grants) != 1 {
		t.Fatalf("After ran for grants %v, want only the login's", f.grants)
	}
}

func TestABeforeFailureIsAServerError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := newKey(t)
	refreshToken := f.login(t, key)
	f.before = errors.New("the database is down")
	if status, body := f.refresh(t, refreshToken, key); status != http.StatusInternalServerError || body["error"] != "server_error" {
		t.Fatalf("refresh with a failing Before = %d %v, want 500 server_error", status, body)
	}
	f.before = nil
	if status, body := f.refresh(t, refreshToken, key); status != http.StatusOK {
		t.Fatalf("refresh once Before succeeds = %d %v, want 200", status, body)
	}
	if got := f.grants; len(got) != 2 || got[0] != oauth2.GrantTypeDeviceCode || got[1] != oauth2.GrantTypeRefreshToken {
		t.Fatalf("After saw grants %v, want the device code then the refresh grant", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestNewRefusesAConfigurationItCouldNotServe(t *testing.T) {
	t.Parallel()
	sound := oauth.Config{
		DeviceLifetime: time.Minute, AccessLifetime: time.Minute, RefreshLifetime: time.Hour,
		VerificationURL: "https://dispatch.example/credentials/machine", ProofSkew: time.Minute,
		Exchange: oauth.ExchangeConfig{Registry: identities{}.registry(t)},
	}
	for name, spoil := range map[string]func(*oauth.Config){
		"no device lifetime":          func(c *oauth.Config) { c.DeviceLifetime = 0 },
		"no refresh lifetime":         func(c *oauth.Config) { c.RefreshLifetime = 0 },
		"a negative refresh lifetime": func(c *oauth.Config) { c.RefreshLifetime = -1 },
		"no access lifetime":          func(c *oauth.Config) { c.AccessLifetime = 0 },
		"no proof skew":               func(c *oauth.Config) { c.ProofSkew = 0 },
		"a machine's type with nothing to mint its credential": func(c *oauth.Config) {
			c.Exchange.Registry = identities{googleIssuer: issuer{URL: "https://accounts.example", Audience: "broker-machines", Keys: oidc.NewKeysAt("https://accounts.example/keys")}}.registry(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := sound
			spoil(&c)
			if _, err := oauth.New(c, nil); err == nil {
				t.Errorf("oauth.New with %s = nil, want an error", name)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestNormalizeUserCode(t *testing.T) {
	t.Parallel()
	for typed, want := range map[string]string{
		"ABCD-EFGH":   "ABCD-EFGH",
		"abcd-efgh":   "ABCD-EFGH",
		"abcdefgh":    "ABCD-EFGH",
		" ab cd efgh": "ABCD-EFGH",
		"abcd efgh":   "ABCD-EFGH",
		"abc":         "ABC",
	} {
		if got := oauth.NormalizeUserCode(typed); got != want {
			t.Errorf("NormalizeUserCode(%q) = %q, want %q", typed, got, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestNewUserCodeIsTheBrokersFormat(t *testing.T) {
	t.Parallel()
	for range 50 {
		code, err := oauth.NewUserCode()
		if err != nil {
			t.Fatal(err)
		}
		if !userCodePattern.MatchString(code) || strings.ContainsAny(code, "01IO") {
			t.Fatalf("NewUserCode() = %q, want XXXX-XXXX with no 0, 1, I or O", code)
		}
	}
}

func TestDeviceGrantMalformedClaimsReachTokenHooks(t *testing.T) {
	t.Parallel()
	postForm := func(t *testing.T, target string, form url.Values, key *ecdsa.PrivateKey, extraHeaders map[string]string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if key != nil {
			req.Header.Set("DPoP", dpopProof(t, key, target))
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode %s answer: %v", target, err)
		}
		return resp.StatusCode, body
	}

	startApproved := func(t *testing.T, rig *ciphertest.Rig, key *ecdsa.PrivateKey) string {
		t.Helper()
		compact, err := record.Sign(key, rig.URL, []record.AuthorizationDetail{
			{Type: "launcher_credential", Identifier: "example-host-devbox"},
		}, "", "outside@outside.example", nil, time.Now())
		if err != nil {
			t.Fatalf("record.Sign: %v", err)
		}
		status, body := postForm(t, rig.URL+"/v1/oauth/device_authorization", url.Values{
			"client_id": {oauthwire.ClientID},
			"scope":     {oauthwire.Scope},
			"dpop_jkt":  {thumbprint(t, key)},
			"request":   {compact},
		}, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("device_authorization = %d %v, want 200", status, body)
		}
		deviceCode, _ := body["device_code"].(string)
		userCode, _ := body["user_code"].(string)
		rig.DecideMachineLoginAs(t, "outside@outside.example", userCode, true)
		return deviceCode
	}

	edgeHeaders := map[string]string{"X-Forwarded-For": "203.0.113.10, 35.191.0.1"}

	t.Run("malformed operator reaches edge hook", func(t *testing.T) {
		rig := ciphertest.NewRig(t, ciphertest.WithEdge())
		key := newKey(t)
		deviceCode := startApproved(t, rig, key)
		_, sig, _ := strings.Cut(deviceCode, ".")
		tag, err := rig.Store.Pool.Exec(context.Background(),
			`update oauth_device_codes set request = jsonb_set(request, '{session,extra,operator}', '42') where signature = $1`, sig)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("rewrite operator claim: %v (rows=%d)", err, tag.RowsAffected())
		}
		status, body := postForm(t, rig.EdgeURL+"/v1/oauth/token", url.Values{
			"grant_type":  {deviceGrant},
			"client_id":   {oauthwire.ClientID},
			"device_code": {deviceCode},
		}, key, edgeHeaders)
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["code"] != "EDGE_WORKSPACE_LOGIN" {
			t.Fatalf("edge token poll with malformed operator = %d %v, want 400 invalid_grant EDGE_WORKSPACE_LOGIN", status, body)
		}
	})

	t.Run("malformed credential_id reaches machine hook", func(t *testing.T) {
		rig := ciphertest.NewRig(t, ciphertest.WithEdge())
		for _, tc := range []struct {
			name    string
			url     string
			headers map[string]string
		}{
			{"broker address", rig.URL + "/v1/oauth/token", nil},
			{"edge address", rig.EdgeURL + "/v1/oauth/token", edgeHeaders},
		} {
			t.Run(tc.name, func(t *testing.T) {
				key := newKey(t)
				deviceCode := startApproved(t, rig, key)
				_, sig, _ := strings.Cut(deviceCode, ".")
				tag, err := rig.Store.Pool.Exec(context.Background(),
					`update oauth_device_codes set request = jsonb_set(request, '{session,extra,credential_id}', '42') where signature = $1`, sig)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("rewrite credential_id claim: %v (rows=%d)", err, tag.RowsAffected())
				}
				status, body := postForm(t, tc.url, url.Values{
					"grant_type":  {deviceGrant},
					"client_id":   {oauthwire.ClientID},
					"device_code": {deviceCode},
				}, key, tc.headers)
				if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
					t.Fatalf("%s token poll with malformed credential_id = %d %v, want 400 invalid_grant", tc.name, status, body)
				}
			})
		}
	})

	t.Run("partial typed claims still drive the hold check", func(t *testing.T) {
		d := newHoldDispatch(t, nil, person)
		d.hold(person)
		f := newFixtureWith(t, d.configure)
		key := newKey(t)
		deviceCode, userCode := f.authorize(t, key)
		credID := f.newCredential(t)
		if err := f.provider.ApproveDevice(context.Background(), userCode, true, oauthwire.Claims{
			CredentialID: credID,
			Operator:     person,
		}); err != nil {
			t.Fatalf("ApproveDevice: %v", err)
		}
		_, sig, _ := strings.Cut(deviceCode, ".")
		tag, err := f.pool.Exec(context.Background(),
			`update oauth_device_codes set request = jsonb_set(request, '{session,extra,session}', '42') where signature = $1`, sig)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("rewrite unrelated session claim: %v (rows=%d)", err, tag.RowsAffected())
		}
		status, body := f.poll(t, deviceCode, key)
		if status != http.StatusBadRequest || body["error"] != oauthwire.MembershipHeld {
			t.Fatalf("token poll for held operator with another malformed claim = %d %v, want 400 %s", status, body, oauthwire.MembershipHeld)
		}
	})
}
