package api_test

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session's token that is bound to the NATS auth service's reader lets its holder connect to the
// hub and do nothing else: no route of the broker takes it as a credential, no trade takes it, and a
// service that asks the broker about it hears that it is not live. The same token without the binding
// is live to that service.
func TestATokenThatOnlyTheHubReadsOpensNothingElse(t *testing.T) {
	t.Parallel()
	free := ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit = &free
		d.LauncherLimits = &api.LauncherLimits{PerAddress: free, PerLogin: free, PerAccount: free}
	})
	hold := newHoldRig(t)
	hub := config.NATSAuthReader()
	key := newSigningKey(t)
	mint := func(session string, readers []string) string {
		t.Helper()
		token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
			Session: session, Principal: "person:ada@example.com", Subject: session, ExpiresAt: time.Now().Add(time.Hour),
			Claims: oauthwire.Claims{Session: session, Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson,
				Projects: []string{"ACME"}, Introspectors: readers},
		}), thumbprintOf(t, key))
		if err != nil {
			t.Fatalf("mint the token of %s: %v", session, err)
		}
		return token
	}
	hubOnly := mint("example-hub-only", []string{string(hub.Kind) + ":" + hub.Address})
	readByAll := mint("example-read-by-all", nil)

	requireLiveAtTheHub := func(when string) {
		t.Helper()
		got, err := ts.deps.OAuth.IntrospectAs(testwait.Context(t), hubOnly, hub)
		if err != nil || !got.Active || got.Session != "example-hub-only" || got.Thumbprint != thumbprintOf(t, key) {
			t.Fatalf("the hub reads the token %s as %+v, %v, want it live for its session and its key", when, got, err)
		}
	}
	requireLiveAtTheHub("before it is shown to a route")

	if got := ts.introspectToken(t, readByAll); !got.Active {
		t.Error("Dispatch reads the token without the binding as not live: the test's tokens are no good tokens")
	}
	if got := ts.introspectToken(t, hubOnly); !reflect.DeepEqual(got, oauthwire.Introspection{}) {
		t.Errorf("Dispatch reads the token that only the hub reads as %+v, want not live and nothing else", got)
	}
	status, body := ts.ui(t, http.MethodPost, introspectionBatchPath, map[string]any{"tokens": []string{hubOnly, readByAll}})
	read := decode[struct {
		Results []struct {
			Answer map[string]any `json:"answer"`
		} `json:"results"`
	}](t, body)
	if status != http.StatusOK || len(read.Results) != 2 || read.Results[1].Answer["active"] != true ||
		!reflect.DeepEqual(read.Results[0].Answer, map[string]any{"active": false}) {
		t.Errorf("Dispatch reads both tokens in one request as %d %s, want the first not live and the second live", status, body)
	}

	client := &http.Client{
		Transport:     cipherclient.NewDPoPTransport(key, http.DefaultTransport),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ask := func(route api.CallerRoute, scheme, credential string) string {
		t.Helper()
		base, sign := ts.URL, proof.Sign
		switch route.Class {
		case api.KeySetOperator, api.KeySetHoldRead:
			base = hold.url
		case api.CallerLauncher:
			sign = proof.SignLauncher
		}
		target := base + concretePath(route.Pattern)
		signed, err := sign(key, uuid.NewString(), route.Method, target, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got := send(t, client, request(t, route.Method, target, nil, map[string]string{
			"Authorization": scheme + " " + credential, "Cookie": "__Host-broker-session=" + credential, "Proof": signed,
		}))
		return statusAndCode(got.status, got.body)
	}
	for _, route := range api.CallerRoutes() {
		for _, scheme := range []string{"Bearer", "DPoP"} {
			got := ask(route, scheme, hubOnly)
			if route.Class == api.CallerPublic || route.Class == api.CallerPerson {
				if stranger := ask(route, scheme, "a-token-nobody-issued"); got != stranger {
					t.Errorf("%s %s with the token as %s = %s, want %s as with a token that nobody issued", route.Method, route.Pattern, scheme, got, stranger)
				}
				continue
			}
			if !strings.HasPrefix(got, "401 ") && !strings.HasPrefix(got, "403 ") {
				t.Errorf("%s %s with the token as %s = %s, want it refused", route.Method, route.Pattern, scheme, got)
			}
		}
	}

	exchange := func(subjectType string, more url.Values) url.Values {
		form := url.Values{
			"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
			"subject_token": {hubOnly}, oauth.FormSubjectTokenType: {subjectType},
		}
		for field, values := range more {
			form[field] = values
		}
		return form
	}
	for name, form := range map[string]url.Values{
		"a trade for its own session":     exchange(oauthwire.SubjectTokenTypeAccessToken, url.Values{oauthwire.FormSession: {"example-hub-only"}}),
		"a trade for another session":     exchange(oauthwire.SubjectTokenTypeAccessToken, url.Values{oauthwire.FormSession: {"example-other"}}),
		"a trade as a pod's token":        exchange(oauthwire.SubjectTokenTypeKubernetes, url.Values{oauthwire.FormSession: {"example-hub-only"}}),
		"a trade for a proxy placeholder": exchange(oauthwire.SubjectTokenTypeAccessToken, url.Values{"requested_token_type": {oauthwire.TokenTypeProxyPlaceholder}}),
		"a daemon's trade for a session":  ciphertest.DelegationForm("example-hub-only", hubOnly),
		"a refresh":                       {"grant_type": {"refresh_token"}, "client_id": {oauthwire.ExchangeClientID}, "refresh_token": {hubOnly}},
		"a device code":                   {"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {oauthwire.ExchangeClientID}, "device_code": {hubOnly}},
	} {
		if got, token := ts.tradeForm(t, key, form); got.status < 400 || got.status > 403 || token != "" {
			t.Errorf("%s = %+v, want it refused with no token", name, got)
		}
	}

	refused := func(name string, status int, body []byte) {
		t.Helper()
		if status < 400 || status > 403 {
			t.Errorf("%s with the token = %d %s, want it refused", name, status, body)
		}
	}
	status, body = ts.tokenLogin(t, hubOnly, ts.daemonRequest(t, key))
	refused("a service's login", status, body)
	status, body = ts.registerPane(t, hubOnly, "example-pane", thumbprintOf(t, newSigningKey(t)), 1)
	refused("the registration of a pane", status, body)
	status, body = ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", hubOnly, map[string]any{"session": "example-pane"})
	refused("the release of a pane", status, body)

	var tokens, others int
	if err := ts.Store.Pool.QueryRow(testwait.Context(t), `select (select count(*) from oauth_access_tokens) + (select count(*) from oauth_narrowed_access_tokens),
		(select count(*) from oauth_refresh_tokens) + (select count(*) from launcher_credentials) + (select count(*) from enrollments) + (select count(*) from requests)`).Scan(&tokens, &others); err != nil {
		t.Fatal(err)
	}
	if tokens != 2 || others != 0 {
		t.Errorf("the broker holds %d access tokens and %d other credentials and requests, want the two tokens of this test alone", tokens, others)
	}
	requireLiveAtTheHub("after every refusal")
}
