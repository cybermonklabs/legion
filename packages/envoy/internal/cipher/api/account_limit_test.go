package api_test

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/approval"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type countingAccountTokens struct {
	identity.CallerVerifier
	verified atomic.Int64
}

func (c *countingAccountTokens) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	c.verified.Add(1)
	return c.CallerVerifier.VerifyCaller(ctx, raw)
}

func countVerifications(d *api.Deps) *countingAccountTokens {
	counting := &countingAccountTokens{CallerVerifier: d.Callers[0]}
	d.Callers = []identity.CallerVerifier{counting}
	return counting
}

func accountCall(t *testing.T, ts *testServer, introspect bool, bearer, address string) (int, http.Header, []byte) {
	t.Helper()
	method, path, body := http.MethodGet, "/v1/pending?approver="+url.QueryEscape(testApprover), io.Reader(nil)
	if introspect {
		method, path, body = http.MethodPost, "/v1/oauth/introspect", strings.NewReader(url.Values{"token": {"example-unknown-token"}}.Encode())
	}
	request, err := http.NewRequest(method, ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if introspect {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("X-Forwarded-For", address)
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, answer
}

func TestAForgedAccountTokenFloodStopsReachingTheVerifier(t *testing.T) {
	t.Parallel()
	var counting *countingAccountTokens
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2}
		d.TrustedProxyHeader = "X-Forwarded-For"
		counting = countVerifications(d)
	})
	forged := ts.podIssuer.Mint(t, oidctest.NewKey(t, "forger"), ts.podIssuer.Claims(dispatchAccount, podAudience))
	const flooder = "198.51.100.1"

	fetchesBefore := ts.podIssuer.JWKSFetches()
	for i := range 2 {
		if status, _, body := accountCall(t, ts, false, forged, flooder); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "ACCOUNT_TOKEN_INVALID" {
			t.Fatalf("forged token %d, inside the bucket = %d %s, want 401 ACCOUNT_TOKEN_INVALID", i, status, body)
		}
	}
	if got := counting.verified.Load(); got != 2 {
		t.Fatalf("verifications inside the bucket = %d, want 2", got)
	}
	fetchesAdmitted := ts.podIssuer.JWKSFetches()
	if fetchesAdmitted == fetchesBefore {
		t.Fatalf("the issuer's keys were fetched %d times for the admitted forgeries, want a refetch: the cost this bucket bounds", fetchesAdmitted-fetchesBefore)
	}

	for i := range 10 {
		status, headers, body := accountCall(t, ts, false, forged, flooder)
		if status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" || decode[wireError](t, body).Code != "RATE_LIMITED" {
			t.Fatalf("forged token %d past the bucket = %d Retry-After=%q %s, want 429 RATE_LIMITED with Retry-After 3600", i, status, headers.Get("Retry-After"), body)
		}
	}
	if got := counting.verified.Load(); got != 2 {
		t.Fatalf("verifications after ten refused forgeries = %d, want still 2: a refused request must not reach the verifier", got)
	}
	if got := ts.podIssuer.JWKSFetches(); got != fetchesAdmitted {
		t.Fatalf("the issuer's keys were fetched %d more times for ten refused forgeries, want none", got-fetchesAdmitted)
	}

	const listed = "198.51.100.2"
	if status, _, body := accountCall(t, ts, false, ts.uiToken, listed); status != http.StatusOK {
		t.Fatalf("the listed caller's GET /v1/pending from its own address after the flood = %d %s, want 200", status, body)
	}
	if status, _, body := accountCall(t, ts, true, ts.uiToken, listed); status != http.StatusOK {
		t.Fatalf("the listed caller's independent introspection = %d %s, want 200", status, body)
	}
	if got := counting.verified.Load(); got != 4 {
		t.Fatalf("verifications after the listed caller's two requests = %d, want 4", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAListedCallersOrdinaryTrafficIsNotRefused(t *testing.T) {
	t.Parallel()
	var counting *countingAccountTokens
	ts := newTestServerWith(t, func(d *api.Deps) { counting = countVerifications(d) })
	sent := api.DefaultAccountLimit.Burst
	for i := range sent {
		if status, _, body := accountCall(t, ts, false, ts.uiToken, "198.51.100.3"); status != http.StatusOK {
			t.Fatalf("the listed caller's request %d of %d = %d %s, want 200", i, sent, status, body)
		}
	}
	if got := counting.verified.Load(); got != int64(sent) {
		t.Fatalf("verifications = %d, want %d: one for every request", got, sent)
	}
}

const floodTokens = 60

const floodKeys = 4

var floodSigningKeys = newFloodSigningKeys()

func newFloodSigningKeys() []*oidctest.Key {
	keys := make([]*oidctest.Key, floodKeys)
	for i := range keys {
		keys[i] = oidctest.NewKey(floodKeysTB{}, fmt.Sprintf("never-published-%d", i))
	}
	return keys
}

type floodKeysTB struct{}

func (floodKeysTB) Helper()                           {}
func (floodKeysTB) Cleanup(func())                    {}
func (floodKeysTB) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

func floodAddress(i int) string { return fmt.Sprintf("198.51.100.%d", i+1) }

const listedAddress = "198.51.100.200"

func forgedFlood(t *testing.T, issuer *oidctest.Issuer, claims map[string]any, count int) []string {
	t.Helper()
	flood := make([]string, count)
	for i := range flood {
		forgery := maps.Clone(claims)
		forgery["jti"] = fmt.Sprintf("forgery-%d", i)
		flood[i] = issuer.Mint(t, floodSigningKeys[i%len(floodSigningKeys)], forgery)
	}
	return flood
}

// If this test fails because it is brittle, delete it.
func TestAForgedAccountTokenFloodFromManyAddressesCostsOneFetchPerMinute(t *testing.T) {
	t.Parallel()
	var counting *countingAccountTokens
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.TrustedProxyHeader = "X-Forwarded-For"
		counting = countVerifications(d)
	})
	if status, _, body := accountCall(t, ts, false, ts.uiToken, listedAddress); status != http.StatusOK {
		t.Fatalf("the listed caller's GET /v1/pending = %d %s, want 200: the key set has to be cached before the flood", status, body)
	}
	verifiedBefore, fetchesBefore := counting.verified.Load(), ts.podIssuer.JWKSFetches()

	flood := forgedFlood(t, ts.podIssuer, ts.podIssuer.Claims(dispatchAccount, podAudience), floodTokens)
	started := time.Now()
	for i, forged := range flood {
		if status, _, body := accountCall(t, ts, i%2 == 1, forged, floodAddress(i)); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "ACCOUNT_TOKEN_INVALID" {
			t.Fatalf("forged token %d from %s = %d %s, want 401 ACCOUNT_TOKEN_INVALID", i, floodAddress(i), status, body)
		}
	}
	elapsed := time.Since(started)

	if got := counting.verified.Load() - verifiedBefore; got != floodTokens {
		t.Fatalf("verifications for the flood = %d, want %d: one address per token, so every address's own bucket admits its one request and every forgery reaches the verifier", got, floodTokens)
	}
	if got := ts.podIssuer.JWKSFetches() - fetchesBefore; got != 1 {
		t.Fatalf("the issuer's key set was read %d times for %d forged tokens from %d addresses in %s, want exactly 1: oidc.DefaultKeysMinRefresh is %s, so the first miss costs one read and the rest fall inside its window", got, floodTokens, floodTokens, elapsed, oidc.DefaultKeysMinRefresh)
	}
}

func TestAForgedAccountTokenFloodCostsAFetchEachWithoutTheKeyCachesMinimumRefresh(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	published := issuer.PublishKey(t, "google-signing-key")
	keys, err := oidc.NewKeys(context.Background(), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	keys.MinRefresh = 0

	var counting *countingAccountTokens
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.TrustedProxyHeader = "X-Forwarded-For"
		d.APIAccounts[ofGoogle(listenerGoogleAccount)] = ciphertest.Caller(t, dispatchCaller)
		d.Callers = []identity.CallerVerifier{googleCaller(t, issuer.URL(), keys, machineAudience)}
		counting = countVerifications(d)
	})

	if status, _, body := accountCall(t, ts, false, googleIdentityToken(t, issuer, published, listenerGoogleAccount), listedAddress); status != http.StatusOK {
		t.Fatalf("the listed Google caller's GET /v1/pending = %d %s, want 200: the key set has to be cached before the flood", status, body)
	}
	verifiedBefore, fetchesBefore := counting.verified.Load(), issuer.JWKSFetches()

	forgery := issuer.Claims(listenerGoogleAccount, machineAudience)
	forgery["email"], forgery["email_verified"] = listenerGoogleAccount, true
	for i, forged := range forgedFlood(t, issuer, forgery, floodTokens) {
		if status, _, body := accountCall(t, ts, i%2 == 1, forged, floodAddress(i)); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "ACCOUNT_TOKEN_INVALID" {
			t.Fatalf("forged Google token %d from %s = %d %s, want 401 ACCOUNT_TOKEN_INVALID", i, floodAddress(i), status, body)
		}
	}
	if got := counting.verified.Load() - verifiedBefore; got != floodTokens {
		t.Fatalf("verifications for the flood = %d, want %d: every forgery has to reach the verifier for its reads to be counted", got, floodTokens)
	}
	if got := issuer.JWKSFetches() - fetchesBefore; got != floodTokens {
		t.Fatalf("the issuer's key set was read %d times for %d forged tokens against a cache with no minimum refresh, want %d: one for every token, since every miss reopens the window at once", got, floodTokens, floodTokens)
	}
}

func browserCall(t *testing.T, ts *testServer, path, address string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Forwarded-For", address)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, answer
}

// If this test fails because it is brittle, delete it.
func TestAFloodedPageAnswersThePagesOwn429AndNamesNoToken(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 3}
		d.TrustedProxyHeader = "X-Forwarded-For"
	})
	const (
		flooder    = "198.51.100.4"
		recordID   = "c92c8c55d333d24204fcb453596cf1c784ea2755e6fc963c1176314c3e2bee9f"
		stylesheet = "/approve/assets/approve.css"
	)
	page := "/approve/" + recordID
	spenders := []string{page, "/signin/callback", "/signin/status"}

	for _, path := range spenders {
		if status, _, body := browserCall(t, ts, path, flooder); status == http.StatusTooManyRequests {
			t.Fatalf("GET %s inside the bucket = %d %s, want anything but a refusal", path, status, body)
		}
	}
	if status, _, body := browserCall(t, ts, stylesheet, flooder); status != http.StatusOK {
		t.Fatalf("the stylesheet inside the bucket = %d %s, want 200", status, body)
	}

	for _, path := range spenders[:2] {
		status, headers, body := browserCall(t, ts, path, flooder)
		if status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" {
			t.Fatalf("GET %s past the bucket = %d Retry-After=%q %s, want 429 with Retry-After 3600",
				path, status, headers.Get("Retry-After"), body)
		}
		requirePageLimitHeaders(t, headers)
		text := string(body)
		if !strings.Contains(text, "<html") || !strings.Contains(text, "Too many requests") {
			t.Errorf("GET %s past the bucket answered:\n%s\nwant the page's own refusal page", path, text)
		}
		for _, word := range []string{"serviceaccount", "token"} {
			if strings.Contains(strings.ToLower(text), word) {
				t.Errorf("GET %s past the bucket names %q, which this caller never sent:\n%s", path, word, text)
			}
		}
	}

	status, headers, body := browserCall(t, ts, "/signin/status", flooder)
	if status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" || decode[wireError](t, body).Code != "RATE_LIMITED" {
		t.Fatalf("GET /signin/status past the bucket = %d Retry-After=%q %s, want 429 RATE_LIMITED with Retry-After 3600",
			status, headers.Get("Retry-After"), body)
	}
	for _, word := range []string{"serviceaccount", "token"} {
		if strings.Contains(strings.ToLower(string(body)), word) {
			t.Errorf("GET /signin/status past the bucket names %q, which no caller of it sends: %s", word, body)
		}
	}
	if status, _, body := browserCall(t, ts, stylesheet, flooder); status != http.StatusOK {
		t.Fatalf("the stylesheet past the bucket = %d %s, want 200: it spends nothing", status, body)
	}
}

func requirePageLimitHeaders(t *testing.T, headers http.Header) {
	t.Helper()
	for header, want := range map[string]string{
		"Content-Security-Policy": approval.ContentSecurityPolicy,
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "same-origin",
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"Content-Type":            "text/html; charset=utf-8",
	} {
		if got := headers.Get(header); got != want {
			t.Errorf("browser bucket refusal: %s = %q, want %q", header, got, want)
		}
	}
}
