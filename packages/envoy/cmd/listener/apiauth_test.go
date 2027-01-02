package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/health"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// A listener whose OIDC issuer does not answer discovery at start, and that takes no Google
// identity, comes up ready and serves while it tries again: /healthz answers 200 with "oidc" false
// and "google" null, /v1 serves the shared token, and a projected token is answered 503 with
// Retry-After, though NATS is up and its stores are open. Once the issuer answers, the projected
// token is admitted and "oidc" reads true, with no restart.
func TestAListenerWhoseOIDCIssuerFailsAtStartServesOnceItAnswers(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-test-key")
	projected := issuer.Mint(t, key, issuer.Claims(callerstest.Subject, callerstest.Audience))
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "box-oidc",
		"ENVOY_OIDC_ISSUER="+issuer.URL(), "ENVOY_OIDC_AUDIENCE="+callerstest.Audience)
	listener.WaitForOutput(t, discoveryFailedLine)
	listener.waitHealthy(t)
	wantHealthz := func(oidcRead bool) {
		t.Helper()
		status, body := callListener(t, listener.port, http.MethodGet, "/healthz", "")
		var health listenerwire.Health
		if err := json.Unmarshal([]byte(body), &health); err != nil || status != http.StatusOK || health.OIDC == nil || *health.OIDC != oidcRead || !strings.Contains(body, `"google":null`) {
			t.Fatalf("/healthz = %d %s (%v), want 200 with oidc %t and google null", status, body, err, oidcRead)
		}
	}
	callProjected := func() *http.Response {
		t.Helper()
		request := mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+signedInRead)
		request.Header.Set("Authorization", "Bearer "+projected)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		_ = response.Body.Close()
		return response
	}

	wantHealthz(false)
	if status, body := callListener(t, listener.port, http.MethodGet, signedInRead, ""); status != signedInStatus {
		t.Fatalf("/v1 on the shared token while discovery fails = %d %s, want %d", status, body, signedInStatus)
	}
	if response := callProjected(); response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" {
		t.Fatalf("a projected token while discovery fails = %d (Retry-After %q), want 503 with Retry-After", response.StatusCode, response.Header.Get("Retry-After"))
	}

	issuer.FailDiscovery(0)
	answering := time.Now()
	parttest.WaitFor(t, "a projected token to be admitted once the issuer answers", func() bool {
		return callProjected().StatusCode == signedInStatus
	})
	t.Logf("a projected token was admitted %s after the issuer began to answer discovery", time.Since(answering).Round(time.Millisecond))
	wantHealthz(true)
	select {
	case <-listener.Exited:
		t.Fatalf("the listener exited while it waited for its issuer:\n%s", listener.Output.String())
	default:
	}
}

// A listener that takes Google identities serves while Google's discovery fails, as it does while
// its cluster issuer's does: /v1 serves the shared token and a projected token beside it, and
// answers a listed account's Google identity token 503 with Retry-After: 1 until Google's issuer
// answers, then admits it. /healthz's "google" field reads false until then and true after, beside
// "oidc", which is true once the projected token has been checked.
func TestAPIAuthAndHealthzServeWhileGoogleDiscoveryFails(t *testing.T) {
	t.Parallel()
	cluster := callerstest.NewClusterIssuer(t)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-signing-key")
	claims := issuer.Claims("118000000000000000001", callerstest.GoogleAudience)
	claims["email"], claims["email_verified"] = callerstest.GoogleAccount, true
	googleToken := issuer.Mint(t, key, claims)
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	google := &callers.GoogleIdentities{Audience: callerstest.GoogleAudience, Verifier: oidc.NewLazyVerifier(issuer.URL(), callerstest.GoogleAudience), Accounts: []string{callerstest.GoogleAccount}}
	var logged cmdtest.LockedBuffer
	auth := callers.Auth{Token: "expected-token", Verifier: cluster.Verifier, Google: google, Logger: logging.NewWithWriter("test-machine", &logged)}
	handler := callers.Admit(auth, callerstest.NoContent)
	serve := func(bearer string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", "Bearer "+bearer))
		return recorder
	}
	var starting atomic.Pointer[health.Parts]
	healthz := http.NewServeMux()
	health.RegisterProbeRoutes(healthz, &starting, nil, startup.New(startup.Config{Logger: auth.Logger}), func(health *listenerwire.Health) { callers.IssuerHealth(auth, health) })
	wantIssuers := func(oidcRead, googleRead bool) {
		t.Helper()
		recorder := httptest.NewRecorder()
		healthz.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body listenerwire.Health
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.OIDC == nil || body.Google == nil || *body.OIDC != oidcRead || *body.Google != googleRead {
			t.Fatalf("/healthz = %s (%v), want oidc %t and google %t", recorder.Body.String(), err, oidcRead, googleRead)
		}
	}

	for name, bearer := range map[string]string{"the shared token": "expected-token", "a projected token": cluster.Token(t, callerstest.Subject)} {
		if recorder := serve(bearer); recorder.Code != http.StatusNoContent {
			t.Fatalf("%s while Google's discovery fails = %d %q, want it served", name, recorder.Code, recorder.Body.String())
		}
	}
	if recorder := serve(googleToken); recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("a Google identity token while Google's discovery fails = %d (Retry-After %q) %q, want 503 with Retry-After: 1", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	wantIssuers(true, false)

	issuer.FailDiscovery(0)
	parttest.WaitFor(t, "the Google identity token to be admitted once Google's issuer answers", func() bool {
		return serve(googleToken).Code == http.StatusNoContent
	})
	wantIssuers(true, true)
}
