package api_test

import (
	"encoding/json"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets/secretstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

const (
	tailnetSource = "TAILNET_READ_TOKEN"
	tailnetAlias  = "TAILNET_READ"
	tailnetStored = "stored-tailnet-key-canary"
)

func newTailnetServer(t *testing.T, exchangeURL, file string) *testServer {
	t.Helper()
	const other = "OTHER_TAILNET_TOKEN"
	value := policytest.TypeValue(policy.TypeTailscaleFederation)
	parsed, err := secrets.ParseValue(policy.TypeTailscaleFederation, value)
	if err != nil {
		t.Fatal(err)
	}
	return newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		superseded := policytest.Secret(tailnetAlias, policy.OwnerShared, policy.TierAgent, tailnetStored)
		superseded.Tags[policy.TagSupersededBy] = tailnetSource
		local.Put(superseded)
		for _, source := range []string{tailnetSource, other} {
			local.Put(policytest.TypeSecret(source, policy.OwnerShared, policy.TierAgent, policy.TypeTailscaleFederation, value))
		}
		current := policytest.Roll(t, d.Machine.Policy, local, d.Machine.Store, policytest.ProfilesFile(
			`{"name": "`+tailnetAlias+`", "source": "`+tailnetSource+`"}`,
			`{"name": "TAILNET_BRIEF", "source": "`+tailnetSource+`", "maxGrant": "30m"}`,
			`{"name": "OTHER_TAILNET_READ", "source": "`+other+`"}`))
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = current, current, current
		minter := secrets.TailscaleFederation{
			Binding:   secrets.TailscaleBinding{Secret: tailnetSource, ClientID: parsed.TailscaleFederation.ClientID},
			TokenFile: file, TokenURL: exchangeURL,
		}
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeTailscaleFederation: {Mint: minter.Mint, Metadata: minter.Metadata}}
	})
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestATailscaleFederationMintsForEachProfileOfTheBoundSecretAlone(t *testing.T) {
	const minted = "tskey-api-" + "for-the-bound-secret"
	var exchanges atomic.Int64
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":1800}`, minted)
	}))
	t.Cleanup(exchange.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(secretstest.UnsignedJWT([]byte(`{}`))), 0o600); err != nil {
		t.Fatal(err)
	}
	logged := policytest.CaptureLog(t)
	ts := newTailnetServer(t, exchange.URL, file)
	id, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	release := func(name string) (int, []byte) {
		t.Helper()
		status, created, body := ts.createFor(t, key, id, "list the devices", 300, name, "WORKER_TOKEN")
		if status != http.StatusOK || created.GrantID == nil {
			t.Fatalf("POST /v1/requests for %s = %d %s, want an automatic grant", name, status, body)
		}
		return ts.session(t, key, id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	}
	for i, name := range []string{tailnetAlias, "TAILNET_BRIEF"} {
		status, body := release(name)
		if got := decode[oldReleaseAnswer](t, body).Values; status != http.StatusOK || got[name] != minted || exchanges.Load() != int64(i+1) {
			t.Fatalf("the release of %s = %d %s after %d exchanges, want the token of one more", name, status, body, exchanges.Load())
		}
	}
	before := exchanges.Load()
	status, body := release("OTHER_TAILNET_READ")
	if status != http.StatusBadGateway || decode[wireError](t, body).Code != "MINT_FAILED" || strings.Contains(string(body), "worker-v1") || strings.Contains(string(body), minted) {
		t.Errorf("the release of a profile of the unbound secret with WORKER_TOKEN = %d %s, want 502 MINT_FAILED and no value", status, body)
	}
	if got := exchanges.Load() - before; got != 0 {
		t.Errorf("the unbound secret's release made %d exchanges, want none", got)
	}
	if !strings.Contains(logged.String(), requests.MintFailedMessage+" name=OTHER_TAILNET_READ type="+policy.TypeTailscaleFederation+" class=binding ") {
		t.Errorf("the log names no mint of class binding for OTHER_TAILNET_READ:\n%s", logged)
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestATailscaleFederationReleaseHandsOverTheExchangedTokenAlone(t *testing.T) {
	const (
		name     = tailnetAlias
		note     = "answer-note-canary"
		lifetime = 1800
	)
	first, second := secretstest.UnsignedJWT([]byte(`{"jti":"first"}`)), secretstest.UnsignedJWT([]byte(`{"jti":"second"}`))
	tokens := map[string]string{first: "tskey-api-" + "for-the-first", second: "tskey-api-" + "for-the-second"}
	var fault atomic.Pointer[http.HandlerFunc]
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answer := fault.Load(); answer != nil {
			(*answer)(w, r)
			return
		}
		token := tokens[r.PostFormValue("jwt")]
		if token == "" {
			t.Errorf("the exchange was sent no token of the file")
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":%d}`, token, lifetime)
	}))
	t.Cleanup(exchange.Close)
	file := filepath.Join(t.TempDir(), "token")
	rotate := func(token string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rotate(first)

	logged := policytest.CaptureLog(t)
	ts := newTailnetServer(t, exchange.URL, file)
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
	refused := func(why string) {
		t.Helper()
		status, body := release()
		if status != http.StatusBadGateway || decode[wireError](t, body).Code != "MINT_FAILED" || strings.Contains(string(body), "worker-v1") {
			t.Errorf("POST values with %s = %d %s, want 502 MINT_FAILED and no value", why, status, body)
		}
		refusals = append(refusals, string(body))
	}
	answers := func(status int, accessToken func(jwt string) string, expiresIn int64) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": accessToken(r.PostFormValue("jwt")), "expires_in": expiresIn, "message": note})
		}
	}
	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
	}{
		{"a refused exchange", answers(http.StatusForbidden, func(jwt string) string { return jwt }, lifetime)},
		{"the projected token as the access token", answers(http.StatusOK, func(jwt string) string { return jwt }, lifetime)},
		{"an access token of white space", answers(http.StatusOK, func(string) string { return " \t" }, lifetime)},
		{"white space around the access token", answers(http.StatusOK, func(string) string { return " " + tokens[first] + "\n" }, lifetime)},
		{"a lifetime no time.Duration holds", answers(http.StatusOK, func(string) string { return tokens[first] }, 9223372037)},
	} {
		fault.Store(&row.answer)
		refused(row.name)
	}
	fault.Store(nil)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	refused("no token file")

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
		for _, secret := range []string{first, second, tokens[first], tokens[second], tailnetStored, note} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the secret %s", where, secret)
			}
		}
	}
}
