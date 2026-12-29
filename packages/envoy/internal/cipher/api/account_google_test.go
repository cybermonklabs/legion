package api_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	listenerGoogleAccount = "example-listener@example-project.iam.gserviceaccount.com"
	strangerGoogleAccount = "example-stranger@example-project.iam.gserviceaccount.com"
	machineAudience       = "https://broker.example/machines"
)

type googleCallers struct {
	*testServer
	issuer *oidctest.Issuer
	key    *oidctest.Key
	keys   *oidc.Keys
}

func newGoogleCallerServer(t *testing.T) *googleCallers {
	t.Helper()
	google := oidctest.New(t)
	key := google.PublishKey(t, "google-key")
	keys, err := oidc.NewKeys(context.Background(), google.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys for Google: %v", err)
	}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[ofGoogle(listenerGoogleAccount)] = ciphertest.Caller(t, "listener")
		d.Callers = append(d.Callers, googleCaller(t, google.URL(), keys, machineAudience))
	})
	return &googleCallers{testServer: ts, issuer: google, key: key, keys: keys}
}

func (g *googleCallers) token(t *testing.T, account, audience string, verified any, issued, expires time.Time) string {
	t.Helper()
	claims := g.issuer.Claims(account, audience)
	claims["email"] = account
	claims["email_verified"] = verified
	claims["iat"] = issued.Unix()
	claims["nbf"] = issued.Unix()
	claims["exp"] = expires.Unix()
	return g.issuer.Mint(t, g.key, claims)
}

func (g *googleCallers) live(t *testing.T, account string) string {
	t.Helper()
	now := time.Now()
	return g.token(t, account, machineAudience, true, now.Add(-5*time.Second), now.Add(time.Hour))
}

func (g *googleCallers) introspect(t *testing.T, bearer string) (int, []byte) {
	t.Helper()
	return g.form(t, "/v1/oauth/introspect", bearer, url.Values{"token": {"a-token-nobody-issued"}})
}

func (g *googleCallers) form(t *testing.T, path, bearer string, values url.Values) (int, []byte) {
	t.Helper()
	headers := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	if bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	return g.raw(t, http.MethodPost, path, headers, strings.NewReader(values.Encode()))
}

func (ts *testServer) raw(t *testing.T, method, path string, headers map[string]string, body io.Reader) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, ts.URL+path, body)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return response.StatusCode, answer
}

// If this test fails because it is brittle, delete it.
func TestAGoogleCallerIsAnsweredOnTheRoutesItsNameCarries(t *testing.T) {
	t.Parallel()
	g := newGoogleCallerServer(t)
	token := g.live(t, listenerGoogleAccount)

	status, body := g.introspect(t, token)
	if status != http.StatusOK || !strings.Contains(string(body), `"active":false`) {
		t.Fatalf("introspection as the Google listener = %d %s, want 200 and an inactive token: a listed Google caller reaches the route its name carries", status, body)
	}

	status, body = g.raw(t, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(testApprover),
		map[string]string{"Authorization": "Bearer " + token}, nil)
	if refusal := decode[wireError](t, body); status != http.StatusForbidden || refusal.Code != "ACCOUNT_LACKS_POWER" {
		t.Fatalf("GET /v1/pending as the Google listener = %d %s, want 403 ACCOUNT_LACKS_POWER: the listener relays no person's decision, whatever it holds", status, body)
	}
}

func TestTheKubernetesCallerStillCallsBesideAGoogleOne(t *testing.T) {
	t.Parallel()
	g := newGoogleCallerServer(t)
	if status, body := g.introspect(t, g.uiToken); status != http.StatusOK {
		t.Fatalf("introspection as the Kubernetes dispatch caller = %d %s, want 200", status, body)
	}
}

func TestEveryGoogleCallerRefusalKeepsItsMeaning(t *testing.T) {
	t.Parallel()
	g := newGoogleCallerServer(t)
	now := time.Now()
	for _, row := range []struct {
		name, token string
		status      int
		code        string
	}{
		{
			name:   "an account BROKER_API_ACCOUNTS does not name",
			token:  g.live(t, strangerGoogleAccount),
			status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED",
		},
		{
			name:   "a token that has expired",
			token:  g.token(t, listenerGoogleAccount, machineAudience, true, now.Add(-2*time.Hour), now.Add(-time.Hour)),
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_EXPIRED",
		},
		{
			name:   "a token minted for another audience",
			token:  g.token(t, listenerGoogleAccount, "https://somewhere.example/else", true, now.Add(-5*time.Second), now.Add(time.Hour)),
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_INVALID",
		},
		{
			name:   "a token that is not a token at all",
			token:  "not-a-jwt",
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_INVALID",
		},
		{
			name:   "a token whose email_verified is not true",
			token:  g.token(t, listenerGoogleAccount, machineAudience, false, now.Add(-5*time.Second), now.Add(time.Hour)),
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_INVALID",
		},
		{
			name:   "a token that lives longer than an hour from its issue",
			token:  g.token(t, listenerGoogleAccount, machineAudience, true, now.Add(-5*time.Second), now.Add(4*time.Hour)),
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_TOO_LONG_LIVED",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := g.introspect(t, row.token)
			refusal := decode[wireError](t, body)
			if status != row.status || refusal.Code != row.code {
				t.Fatalf("introspection with %s = %d %s, want %d %s", row.name, status, body, row.status, row.code)
			}
			if strings.Contains(refusal.Error, row.token) {
				t.Errorf("the refusal repeats the caller's token: %q", refusal.Error)
			}
		})
	}
}

func TestWithNoIssuerAtAllEveryAccountCallerIsOff(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Callers = nil
	})
	status, body := ts.raw(t, http.MethodPost, "/v1/oauth/introspect",
		map[string]string{"Authorization": "Bearer anything", "Content-Type": "application/x-www-form-urlencoded"},
		strings.NewReader("token=a-token-nobody-issued"))
	if refusal := decode[wireError](t, body); status != http.StatusUnauthorized || refusal.Code != "ACCOUNT_TOKENS_OFF" {
		t.Fatalf("introspection on a broker that trusts no issuer = %d %s, want 401 ACCOUNT_TOKENS_OFF", status, body)
	}
}
