package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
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

const tokenNobodyIssued = "a-token-nobody-issued"

func withoutRateLimits(d *api.Deps) {
	free := ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20}
	d.AccountLimit, d.IntrospectionLimit = &free, &free
	d.LauncherLimits = &api.LauncherLimits{PerAddress: free, PerLogin: free, PerAccount: free}
}

// A session's token that is bound to the NATS auth service's reader lets its holder connect to the
// hub and do nothing else. The same token without the binding is live to every service.
func TestATokenThatOnlyTheHubReadsOpensNothingElse(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withoutRateLimits)
	hub, key := config.NATSAuthReader(), newSigningKey(t)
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
	if got := ts.introspectToken(t, readByAll); !got.Active {
		t.Error("Dispatch reads the token without the binding as not live: the test's tokens are no good tokens")
	}
	if live := ts.readsInOneRequest(t, hubOnly, readByAll); !reflect.DeepEqual(live[0], map[string]any{"active": false}) || live[1]["active"] != true {
		t.Errorf("Dispatch reads both tokens in one request as %v, want the first not live and the second live", live)
	}
	ts.requireOpensNothingButTheHub(t, hubOnly, "example-hub-only", key)
}

// requireOpensNothingButTheHub shows token, which is session's and bound to key, to every route, every trade and
// every other reader, and wants from each the answer that a token nobody issued gets. Only a trade of the token
// for another says invalid_grant, as for every live token of a session: none is traded for another. The proper
// credential gets another answer from the same calls, so the refusals are the credential's.
func (ts *testServer) requireOpensNothingButTheHub(t *testing.T, token, session string, key *ecdsa.PrivateKey) {
	t.Helper()
	hold := newHoldRig(t)
	requireLive := func(when string) {
		t.Helper()
		got, err := ts.deps.OAuth.IntrospectAs(testwait.Context(t), token, config.NATSAuthReader())
		if err != nil || !got.Active || got.Session != session || got.Thumbprint != thumbprintOf(t, key) {
			t.Fatalf("the hub reads the token %s as %+v, %v, want it live for its session and its key", when, got, err)
		}
	}
	credentials := func() (stored [2]int) {
		t.Helper()
		if err := ts.Store.Pool.QueryRow(testwait.Context(t), `select (select count(*) from oauth_access_tokens) + (select count(*) from oauth_narrowed_access_tokens),
			(select count(*) from oauth_refresh_tokens) + (select count(*) from launcher_credentials) + (select count(*) from enrollments) + (select count(*) from requests)`).Scan(&stored[0], &stored[1]); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	requireLive("before it is shown to a route")
	before := credentials()

	if got := ts.introspectToken(t, token); !reflect.DeepEqual(got, oauthwire.Introspection{}) {
		t.Errorf("Dispatch reads the token as %+v, want not live and nothing else", got)
	}
	notLive := map[string]any{"active": false}
	if read := ts.readsInOneRequest(t, token, tokenNobodyIssued); !reflect.DeepEqual(read, []map[string]any{notLive, notLive}) {
		t.Errorf("Dispatch reads the token and one that nobody issued in one request as %v, want both not live and nothing else", read)
	}

	client := &http.Client{
		Transport:     cipherclient.NewDPoPTransport(key, http.DefaultTransport),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	prover := uuid.NewString()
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
		signed, err := sign(key, prover, route.Method, target, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got := send(t, client, request(t, route.Method, target, nil, map[string]string{
			"Authorization": scheme + " " + credential, "Cookie": "__Host-broker-session=" + credential, "Proof": signed,
		}))
		return refusalText(got.status, got.body)
	}
	for _, route := range api.CallerRoutes() {
		for _, scheme := range []string{"Bearer", "DPoP"} {
			got, stranger := ask(route, scheme, token), ask(route, scheme, tokenNobodyIssued)
			if got != stranger {
				t.Errorf("%s %s with the token as %s = %s, want %s as with a token that nobody issued", route.Method, route.Pattern, scheme, got, stranger)
			}
			refusal := "401 "
			switch route.Class {
			case api.CallerPublic, api.CallerPerson:
				refusal = ""
			case api.KeySetOperator, api.KeySetHoldRead:
				refusal = "403  not_operator"
			}
			if !strings.HasPrefix(got, refusal) {
				t.Errorf("%s %s with the token as %s = %s, want %s: the route takes no such credential", route.Method, route.Pattern, scheme, got, refusal)
			}
			if route.Class == api.KeySetAccount && scheme == "Bearer" {
				if proper := ask(route, scheme, ts.uiToken); proper == stranger {
					t.Errorf("%s %s with Dispatch's own token = %s, as with a token that nobody issued", route.Method, route.Pattern, proper)
				}
			}
		}
	}

	exchange := func(credential, subjectType string, more url.Values) url.Values {
		form := url.Values{
			"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
			"subject_token": {credential}, oauth.FormSubjectTokenType: {subjectType},
		}
		for field, values := range more {
			form[field] = values
		}
		return form
	}
	for name, form := range map[string]func(credential string) url.Values{
		"a trade for its own session": func(credential string) url.Values {
			return exchange(credential, oauthwire.SubjectTokenTypeAccessToken, url.Values{oauthwire.FormSession: {session}})
		},
		"a trade for another session": func(credential string) url.Values {
			return exchange(credential, oauthwire.SubjectTokenTypeAccessToken, url.Values{oauthwire.FormSession: {"example-other"}})
		},
		"a trade as a pod's token": func(credential string) url.Values {
			return exchange(credential, oauthwire.SubjectTokenTypeKubernetes, url.Values{oauthwire.FormSession: {session}})
		},
		"a trade for a proxy placeholder": func(credential string) url.Values {
			return exchange(credential, oauthwire.SubjectTokenTypeAccessToken, url.Values{"requested_token_type": {oauthwire.TokenTypeProxyPlaceholder}})
		},
		"a daemon's trade for a session": func(credential string) url.Values { return ciphertest.DelegationForm(session, credential) },
		"a refresh": func(credential string) url.Values {
			return url.Values{"grant_type": {"refresh_token"}, "client_id": {oauthwire.ExchangeClientID}, "refresh_token": {credential}}
		},
		"a device code": func(credential string) url.Values {
			return url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {oauthwire.ExchangeClientID}, "device_code": {credential}}
		},
	} {
		got, traded := ts.tradeForm(t, key, form(token))
		want, _ := ts.tradeForm(t, key, form(tokenNobodyIssued))
		if form(token).Get(oauth.FormSubjectTokenType) == oauthwire.SubjectTokenTypeAccessToken {
			want.code = "invalid_grant"
		}
		if got.status != want.status || got.code != want.code || got.status < 400 || got.issued || traded != "" {
			t.Errorf("%s = %+v, want no token and the refusal %d %s", name, got, want.status, want.code)
		}
	}

	for name, call := range map[string]func(credential string) (int, []byte){
		"a service's login": func(credential string) (int, []byte) { return ts.tokenLogin(t, credential, ts.daemonRequest(t, key)) },
		"the registration of a pane": func(credential string) (int, []byte) {
			return ts.registerPane(t, credential, "example-pane", thumbprintOf(t, key), 1)
		},
		"the release of a pane": func(credential string) (int, []byte) {
			return ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", credential, map[string]any{"session": "example-pane"})
		},
	} {
		got, stranger := refusalText(call(token)), refusalText(call(tokenNobodyIssued))
		if got != stranger || !strings.HasPrefix(got, "4") {
			t.Errorf("%s with the token = %s, want the refusal %s, as with a token that nobody issued", name, got, stranger)
		}
	}

	if after := credentials(); after != before {
		t.Errorf("the broker holds %d access tokens and %d other credentials and requests after the refusals, want %d and %d as before", after[0], after[1], before[0], before[1])
	}
	requireLive("after every refusal")

	machine := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "example-daemon-pod")
	if got, _ := ts.tradeAs(t, newSigningKey(t), machine, ciphertest.DaemonExchangeSession); got.status != http.StatusOK || !got.issued {
		t.Errorf("a daemon's trade with its own token = %+v, want a token", got)
	}
	if status, body := ts.registerPane(t, machine, "example-pane", thumbprintOf(t, key), 1); status != http.StatusOK {
		t.Errorf("the registration of a pane with a daemon's own token = %d %s, want 200", status, body)
	}
	enrollment, enrolledKey := ts.newSessionEnrollment(t, "example-runtime", testApprover)
	if status, body := ts.session(t, enrolledKey, enrollment, http.MethodGet, "/v1/enrollments/self", nil); status != http.StatusOK {
		t.Errorf("GET /v1/enrollments/self with an enrollment's own proof = %d %s, want 200", status, body)
	}
}

func (ts *testServer) readsInOneRequest(t *testing.T, tokens ...string) []map[string]any {
	t.Helper()
	status, body := ts.ui(t, http.MethodPost, introspectionBatchPath, map[string]any{"tokens": tokens})
	read := decode[struct {
		Results []struct {
			Answer map[string]any `json:"answer"`
		} `json:"results"`
	}](t, body)
	if status != http.StatusOK || len(read.Results) != len(tokens) {
		t.Fatalf("Dispatch reads %d tokens in one request = %d %s, want an answer for each", len(tokens), status, body)
	}
	answers := make([]map[string]any, len(tokens))
	for i, result := range read.Results {
		answers[i] = result.Answer
	}
	return answers
}

func refusalText(status int, body []byte) string {
	var refusal struct {
		Code        string `json:"code"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &refusal)
	return strings.TrimSpace(fmt.Sprintf("%d %s %s %s", status, refusal.Code, refusal.Error, refusal.Description))
}
