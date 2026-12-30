package api_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secrets/secretstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestATailscaleFederationReleaseHandsOverTheExchangedTokenAlone(t *testing.T) {
	const (
		name     = "TAILNET_READ"
		source   = "TAILNET_READ_TOKEN"
		stored   = "stored-tailnet-key-canary"
		lifetime = 1800
	)
	first, second := secretstest.UnsignedJWT([]byte(`{"jti":"first"}`)), secretstest.UnsignedJWT([]byte(`{"jti":"second"}`))
	tokens := map[string]string{first: "tskey-api-" + "for-the-first", second: "tskey-api-" + "for-the-second"}
	var refuses atomic.Bool
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := tokens[r.PostFormValue("jwt")]
		if refuses.Load() || token == "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"message":%q}`, r.PostFormValue("jwt"))
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":%d}`, token, lifetime)
	}))
	t.Cleanup(exchange.Close)
	file := filepath.Join(t.TempDir(), "token")
	rotate := func(token string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rotate(first)

	logged := policytest.CaptureLog(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		superseded := policytest.Secret(name, policy.OwnerShared, policy.TierAgent, stored)
		superseded.Tags[policy.TagSupersededBy] = source
		local.Put(superseded)
		local.Put(policytest.TypeSecret(source, policy.OwnerShared, policy.TierAgent, policy.TypeTailscaleFederation, policytest.TypeValue(policy.TypeTailscaleFederation)))
		current := policytest.Roll(t, d.Machine.Policy, local, d.Machine.Store,
			policytest.ProfilesFile(`{"name": "`+name+`", "source": "`+source+`"}`))
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = current, current, current
		minter := secrets.TailscaleFederation{TokenFile: file, TokenURL: exchange.URL}
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeTailscaleFederation: {Mint: minter.Mint, Metadata: minter.Metadata}}
	})
	id, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	status, created, body := ts.createFor(t, key, id, "list the devices", 300, name, "WORKER_TOKEN")
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want an automatic grant", status, body)
	}
	release := func() (int, []byte) {
		t.Helper()
		return ts.session(t, key, id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	}

	var grantEnd time.Time
	for _, projected := range []string{first, second} {
		rotate(projected)
		before := time.Now()
		status, body := release()
		after := time.Now()
		answer := decode[struct {
			Values         map[string]string    `json:"values"`
			ExpiresAt      time.Time            `json:"expires_at"`
			ValueExpiresAt map[string]time.Time `json:"value_expires_at"`
		}](t, body)
		if want := map[string]string{name: tokens[projected], "WORKER_TOKEN": "worker-v1"}; status != http.StatusOK || !maps.Equal(answer.Values, want) {
			t.Fatalf("POST values = %d %s, want 200 with %v", status, body, want)
		}
		if named := slices.Collect(maps.Keys(answer.ValueExpiresAt)); !slices.Equal(named, []string{name}) {
			t.Fatalf("value_expires_at names %v, want the minted value alone", named)
		}
		if end := answer.ValueExpiresAt[name]; end.Before(before.Add(lifetime*time.Second)) || end.After(after.Add(lifetime*time.Second)) {
			t.Errorf("the token's end = %s, want %d seconds after its exchange, between %s and %s", end, lifetime, before, after)
		}
		if grantEnd.IsZero() {
			grantEnd = answer.ExpiresAt
		}
		if !answer.ExpiresAt.Equal(grantEnd) || !grantEnd.Before(answer.ValueExpiresAt[name]) {
			t.Errorf("expires_at = %s, want the 300-second grant's own end, %s", answer.ExpiresAt, grantEnd)
		}
	}

	var refusals []string
	for _, fault := range []struct {
		name string
		make func()
	}{
		{"a refused exchange", func() { refuses.Store(true) }},
		{"no token file", func() {
			refuses.Store(false)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		fault.make()
		status, body := release()
		if status != http.StatusBadGateway || decode[wireError](t, body).Code != "MINT_FAILED" {
			t.Errorf("POST values with %s = %d %s, want 502 MINT_FAILED", fault.name, status, body)
		}
		refusals = append(refusals, string(body))
	}

	_, read := ts.session(t, key, id, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
	for where, text := range map[string]string{
		"a refused release":  strings.Join(refusals, "\n"),
		"the request's read": string(read),
		"the log":            logged.String(),
		"the audit table":    strings.Join(ts.column(t, `select row_to_json(audit)::text from audit`), "\n"),
	} {
		if text == "" {
			t.Errorf("%s is empty, so it proves nothing", where)
		}
		for _, secret := range []string{first, second, tokens[first], tokens[second], stored} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the secret %s", where, secret)
			}
		}
	}
}
