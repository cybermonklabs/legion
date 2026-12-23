package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	testProxyURL      = "http://127.0.0.1:13381"
	testCACertificate = "-----BEGIN CERTIFICATE-----\ntest-airlock-ca\n-----END CERTIFICATE-----\n"
)

func newProxiedTestServer(t *testing.T, names []string, adjust func(*api.Deps)) *testServer {
	t.Helper()
	return newProfiledTestServer(t, policytest.KindsFile(), func(d *api.Deps) {
		for _, name := range names {
			proxyTag(t, d, name, "example")
		}
		d.Machine.AirlockProxyURL, d.Machine.ProxyRoots = testProxyURL, func() string { return testCACertificate }
		adjust(d)
	})
}

func proxyTag(t *testing.T, d *api.Deps, name, kind string) {
	t.Helper()
	local := d.Machine.Secrets.(*memory.Store)
	secret, held := local.Get(policytest.ID(name))
	if !held {
		t.Fatalf("tag %s with %s=%s: the store holds no %s", name, policy.TagProxy, kind, policytest.ID(name))
	}
	local.Put(policytest.Proxied(secret, kind))
	if err := d.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh after tagging %s: %v", name, err)
	}
	if served := d.Policy.Get().Secrets[name]; served.Proxy != kind {
		t.Fatalf("after its %s tag names %s, %s is served behind %q; refused %+v", policy.TagProxy, kind, name, served.Proxy, d.Policy.Get().Refused)
	}
}

type wireAirlockValues struct {
	Values  map[string]string `json:"values"`
	Airlock *struct {
		ProxyURL      string `json:"proxy_url"`
		CACertificate string `json:"ca_certificate"`
		ProxyPassword string `json:"proxy_password"`
		Names         map[string]struct {
			Value string            `json:"value"`
			Slots map[string]string `json:"slots"`
			Hosts []string          `json:"hosts"`
		} `json:"names"`
	} `json:"airlock"`
}

// If this test fails because it is brittle, delete it.
func TestTheValuesAnswerCarriesTheAirlock(t *testing.T) {
	t.Parallel()
	const proxyURL, caCertificate = testProxyURL, testCACertificate
	ts := newProxiedTestServer(t, []string{"WORKER_TOKEN"}, func(*api.Deps) {})
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read the worker token", "WORKER_TOKEN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %s, want an automatic grant", body)
	}

	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST values = %d: %s", status, body)
	}
	answer := decode[wireAirlockValues](t, body)
	if len(answer.Values) != 0 {
		t.Fatalf("values = %v; want none: the one granted name is behind the airlock", answer.Values)
	}
	if answer.Airlock == nil {
		t.Fatalf("the answer carries no airlock: %s", body)
	}
	if answer.Airlock.ProxyURL != proxyURL || answer.Airlock.CACertificate != caCertificate {
		t.Errorf("airlock = %+v; want the proxy %q and its certificate", answer.Airlock, proxyURL)
	}
	held, named := answer.Airlock.Names["WORKER_TOKEN"]
	if !named || len(answer.Airlock.Names) != 1 {
		t.Fatalf("airlock names = %v; want WORKER_TOKEN alone", answer.Airlock.Names)
	}
	if !strings.HasPrefix(held.Value, "agent-secrets-placeholder-") {
		t.Errorf("WORKER_TOKEN = %q; want a placeholder", held.Value)
	}
	if held.Slots["value"] != held.Value || len(held.Slots) != 1 {
		t.Errorf("WORKER_TOKEN's slots = %v; want the value slot holding %q", held.Slots, held.Value)
	}
	if len(held.Hosts) != 1 || held.Hosts[0] != "api.example.com" {
		t.Errorf("WORKER_TOKEN's hosts = %v; want its kind's", held.Hosts)
	}
	if password := answer.Airlock.ProxyPassword; password == held.Value || len("agent-secrets:"+password) > 57 || password == "" {
		t.Fatal("want a separate proxy password that fits Basic authentication on one line")
	}
	if strings.Contains(string(body), "worker-v1") {
		t.Errorf("the answer carries WORKER_TOKEN's real value: %s", body)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"expires_at", "values", "airlock"} {
		if _, ok := keys[want]; !ok {
			t.Errorf("the answer has no %q: %s", want, body)
		}
	}
	if len(keys) != 3 {
		t.Errorf("the answer carries %d fields: %s; want expires_at, values and airlock", len(keys), body)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheValuesAnswerCarriesEachNamesVariables(t *testing.T) {
	t.Parallel()
	const kinds = `[{"name": "utest", "hosts": ["api.utest.example"], "ways": ["swap"], "variables": ["U_TOKEN", "U_KEY"]}, ` +
		`{"name": "novars", "hosts": ["api.novars.example"], "ways": ["swap"]}]`
	ts := newProfiledTestServer(t, policytest.KindsFileOf(kinds), func(d *api.Deps) {
		d.Machine.Secrets.(*memory.Store).Put(policytest.Secret("SECOND_TOKEN", policy.OwnerShared, policy.TierAgent, "second-v1"))
		proxyTag(t, d, "WORKER_TOKEN", "utest")
		proxyTag(t, d, "SECOND_TOKEN", "novars")
		d.Machine.AirlockProxyURL, d.Machine.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	})
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read both tokens", "WORKER_TOKEN", "SECOND_TOKEN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %s, want an automatic grant", body)
	}

	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST values = %d: %s", status, body)
	}
	names := rawMembers(t, rawMembers(t, rawMembers(t, body, "the answer")["airlock"], "the answer's airlock")["names"], "the airlock's names")
	for name, want := range map[string]string{"WORKER_TOKEN": `["U_TOKEN","U_KEY"]`, "SECOND_TOKEN": `[]`} {
		got, written := rawMembers(t, names[name], name+"'s entry")["variables"]
		switch {
		case !written:
			t.Errorf("%s's entry writes no variables member; want %s: %s", name, want, body)
		case string(got) != want:
			t.Errorf("%s's entry writes variables %s; want %s: %s", name, got, want, body)
		}
	}
	for _, value := range []string{"worker-v1", "second-v1"} {
		if strings.Contains(string(body), value) {
			t.Errorf("the answer carries the real value %q: %s", value, body)
		}
	}
}

func rawMembers(t *testing.T, raw json.RawMessage, where string) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatalf("%s is no JSON object: %v (%s)", where, err, raw)
	}
	return members
}

// TestAStoredSecretUnderADPoPBlockIsRefusedItsRelease: a stored secret whose name a dpop block of
// the profiles file holds - the inline binding of a capability the broker mints and holds, never a
// stored secret's release - is released to no session. The policy serves no secret by that name
// (policy.ReasonProfileMinted), so a grant of the stored secret made before the block was there is
// answered 403 GRANT_NOT_LIVE at its next release, and a new request for the name 400
// UNKNOWN_SECRET, each a refusal with nothing of the value in it and no placeholder written,
// rather than a broker fault. The broker writes no ERROR line of its own fault for it, as it does
// for a 500. Control: a grant of a secret behind the example kind is released as the airlock, 200
// (TestTheValuesAnswerCarriesTheAirlock). The release's own refusal of a dpop binding
// (requests.ErrMintedOnly, which this route answers 403 MINTED_ONLY naming the rule, never a
// stored secret's release) sits behind that policy rule, and the requests package tests it with
// the set the loader builds before the profiles' apply, the one set where a dpop block binds a
// name the policy serves.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestAStoredSecretUnderADPoPBlockIsRefusedItsRelease(t *testing.T) {
	logged := policytest.CaptureLog(t)
	ts := newProxiedTestServer(t, nil, func(*api.Deps) {})
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read the worker token", "WORKER_TOKEN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %s, want an automatic grant", body)
	}

	ts.machine.Policy = policytest.Roll(t, ts.machine.Policy, ts.Secrets, ts.Store, policytest.KindsFile(
		`{"name": "WORKER_TOKEN", "proxy": {"hosts": ["dispatch.example.com"], "headers": ["Authorization"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/"}]}}`))
	if binding := ts.machine.AirlockRules().Lookup("WORKER_TOKEN"); binding == nil || binding.Inline == nil || binding.Way != proxyrules.WayDPoP {
		t.Fatalf("WORKER_TOKEN's binding = %+v; want the dpop block's inline rule", binding)
	}
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "GRANT_NOT_LIVE" {
		t.Fatalf("POST values of a stored secret under a dpop block = %d %s; want 403 GRANT_NOT_LIVE", status, body)
	}
	if strings.Contains(string(body), "worker-v1") {
		t.Errorf("the refusal carries WORKER_TOKEN's real value: %s", body)
	}
	var rows int
	if err := ts.Store.Pool.QueryRow(t.Context(), `select count(*) from airlock_placeholders where grant_id=$1`, *created.GrantID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the refused release left %d placeholder rows (%v); want none", rows, err)
	}
	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read the worker token again", "WORKER_TOKEN"), "session_id": nil})
	if status != http.StatusBadRequest || decode[wireError](t, body).Code != "UNKNOWN_SECRET" || strings.Contains(string(body), "worker-v1") {
		t.Fatalf("POST /v1/requests for a name a dpop block holds = %d %s; want 400 UNKNOWN_SECRET with nothing of the value", status, body)
	}
	for l := range strings.Lines(logged.String()) {
		if strings.Contains(l, "ERROR") && strings.Contains(l, "read grant values") {
			t.Errorf("the broker logs the refusal as its own fault: %q", l)
		}
	}
}
