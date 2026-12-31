package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/podclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets/secretstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	tailnetName     = "TAILNET_READ"
	tailnetSource   = "TAILNET_READ_TOKEN"
	tailnetClient   = "exampleCNTRL-exampleCNTRL"
	tailnetValue    = `{"client_id": "` + tailnetClient + `"}`
	tailnetLifetime = 3600
)

type tailnetExchange struct {
	*httptest.Server
	refuses atomic.Bool
}

func newTailnetExchange(t *testing.T, tokens map[string]string) *tailnetExchange {
	t.Helper()
	e := &tailnetExchange{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := tokens[r.PostFormValue("jwt")]
		if e.refuses.Load() || token == "" || r.PostFormValue("client_id") != tailnetClient {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"message":%q}`, r.PostFormValue("jwt"))
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":%d}`, token, tailnetLifetime)
	}))
	t.Cleanup(e.Close)
	return e
}

func TestTheTailscaleMinterTakesItsBindingFileAndExchangeFromTheSettings(t *testing.T) {
	t.Parallel()
	projected := secretstest.UnsignedJWT([]byte(`{}`))
	exchange := newTailnetExchange(t, map[string]string{projected: "tskey-api-" + "minted"})
	secretFile := signInClientSecretFile(t)
	mint := func(file, binding, source string) (secrets.Minted, error) {
		t.Helper()
		cfg, err := config.Load(func(name string) string {
			return map[string]string{
				"BROKER_DATABASE_URL":                     "postgres://unused",
				"BROKER_PUBLIC_URL":                       "https://secrets.internal.example",
				"BROKER_MACHINE_LOGIN_URL":                "https://dispatch.example/credentials/machine",
				"BROKER_SECRETS_PREFIX":                   "example/agent-secrets/",
				"BROKER_SECRETS_KMS_KEY_ARN":              "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
				"BROKER_SIGNIN_ISSUER":                    testSignInIssuer,
				"BROKER_SIGNIN_CLIENT_ID":                 ciphertest.SignInClientID,
				"BROKER_SIGNIN_CLIENT_SECRET_FILE":        secretFile,
				"BROKER_SIGNIN_DOMAIN":                    ciphertest.SignInDomain,
				"BROKER_TAILSCALE_TOKEN_FILE":             file,
				"BROKER_TAILSCALE_FEDERATION_SECRET":      binding,
				"BROKER_AIRLOCK_TEST_TAILSCALE_TOKEN_URL": exchange.URL,
			}[name]
		})
		if err != nil {
			t.Fatal(err)
		}
		m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		return m.Minters[policy.TypeTailscaleFederation].Mint(t.Context(), secrets.MintRequest{
			Name: tailnetName, Source: source, Type: policy.TypeTailscaleFederation, Value: tailnetValue,
		})
	}
	file, binding := writeTempFile(t, "token", []byte(projected)), tailnetSource+"="+tailnetClient
	if minted, err := mint(file, binding, tailnetSource); err != nil || minted.Value != "tskey-api-"+"minted" {
		t.Fatalf("the minter answered a value of %d bytes, %v; want the exchange's token", len(minted.Value), err)
	}
	if minted, err := mint(file, binding, "OTHER_TAILNET_TOKEN"); !errors.Is(err, secrets.ErrMintNotBound) || minted.Value != "" {
		t.Fatalf("for a secret the setting does not name the minter answered a value of %d bytes, %v; want ErrMintNotBound", len(minted.Value), err)
	}
	if minted, err := mint("", "", tailnetSource); err == nil || minted.Value != "" || !strings.Contains(err.Error(), "BROKER_TAILSCALE_TOKEN_FILE") {
		t.Fatalf("with neither setting the minter answered a value of %d bytes, %v; want a refusal that names the setting", len(minted.Value), err)
	}
}

type tailnetBroker struct {
	*brokerProcess
	podclient.Pods
	listed, unlisted podclient.Pod
}

func startTailnetBroker(t *testing.T, settings ...string) tailnetBroker {
	t.Helper()
	const (
		podAudience  = "example-broker-pod"
		service      = "example-service"
		otherService = "other-service"
		login        = "system:serviceaccount:example-system:example-service-login"
		otherLogin   = "system:serviceaccount:other-system:other-service-login"
		account      = "system:serviceaccount:example:example-worker"
		otherAccount = "system:serviceaccount:other:other-worker"
	)
	storedValue, err := json.Marshal(tailnetValue)
	if err != nil {
		t.Fatal(err)
	}
	memorySecretsFile := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": [
		{"name": "example/agent-secrets/plain-key", "tags": {"owner": "shared", "tier": "agent"}, "value": "plain-value"},
		{"name": "example/agent-secrets/tailnet-read-token", "tags": {"owner": "shared", "tier": "agent", "type": "tailscale-federation", "requesters": "`+service+`"}, "value": `+string(storedValue)+`}
	]}`))
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	binary, giveUp := brokerGivingUp(t)
	process := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_PROFILES_FILE=" + profilesFile(t, `{"profiles": [{"name": "`+tailnetName+`", "source": "`+tailnetSource+`"}]}`),
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + podAudience,
		"BROKER_SERVICE_LOGINS=" + service + "=" + login + " " + otherService + "=" + otherLogin,
		"BROKER_SERVICES=" + service + "=" + account + " " + otherService + "=" + otherAccount,
	}, settings...)})
	pods := testPods(t, "http://"+process.Addr, podclient.IssuerTokens(t, issuer, podKey, podAudience))
	return tailnetBroker{
		brokerProcess: process, Pods: pods,
		listed:   pods.Enroll(pods.LogIn(service, login), "pod-listed", account),
		unlisted: pods.Enroll(pods.LogIn(otherService, otherLogin), "pod-unlisted", otherAccount),
	}
}

func (b tailnetBroker) release(t *testing.T, name string) func() (int, []byte) {
	t.Helper()
	granted := b.Ask(b.listed, name)
	if granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("the listed service's request for %s = %+v, want granted with no approval", name, granted)
	}
	return func() (int, []byte) {
		t.Helper()
		return b.Signed(b.listed, http.MethodPost, "/v1/grants/"+*granted.GrantID+"/values", nil)
	}
}

func TestABrokerWithNoTailscaleTokenFileRefusesThatMintAlone(t *testing.T) {
	t.Parallel()
	broker := startTailnetBroker(t)
	requireHealthy(t, broker.Addr)
	plain, tailnet := broker.release(t, "PLAIN_KEY"), broker.release(t, tailnetName)
	if status, body := tailnet(); status != http.StatusBadGateway || !strings.Contains(string(body), "MINT_FAILED") {
		t.Errorf("the release of %s = %d %s, want 502 MINT_FAILED", tailnetName, status, body)
	}
	broker.AwaitRecord(t, requests.MintFailedMessage, map[string]any{"name": tailnetName, "class": "refused"})
	if status, body := plain(); status != http.StatusOK || !strings.Contains(string(body), `"PLAIN_KEY":"plain-value"`) {
		t.Errorf("the release of PLAIN_KEY = %d %s, want 200 with its value", status, body)
	}
}

func TestTheBrokerTradesItsProjectedTokenForATailscaleToken(t *testing.T) {
	t.Parallel()
	first, second := secretstest.UnsignedJWT([]byte(`{"jti":"first"}`)), secretstest.UnsignedJWT([]byte(`{"jti":"second"}`))
	tokens := map[string]string{first: "tskey-api-" + "for-the-first", second: "tskey-api-" + "for-the-second"}
	exchange := newTailnetExchange(t, tokens)
	tokenFile := writeTempFile(t, "token", []byte(first))
	broker := startTailnetBroker(t, "BROKER_TAILSCALE_TOKEN_FILE="+tokenFile, "BROKER_TAILSCALE_FEDERATION_SECRET="+tailnetSource+"="+tailnetClient, "BROKER_AIRLOCK_TEST_TAILSCALE_TOKEN_URL="+exchange.URL)

	if refused := broker.Ask(broker.unlisted, tailnetName); refused.State != "denied" || refused.GrantID != nil {
		t.Fatalf("the unlisted service's request = %+v, want denied", refused)
	}
	release := broker.release(t, tailnetName)
	for _, projected := range []string{first, second} {
		if err := os.WriteFile(tokenFile, []byte(projected), 0o600); err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		status, body := release()
		after := time.Now()
		var answer struct {
			Values         map[string]string    `json:"values"`
			ValueExpiresAt map[string]time.Time `json:"value_expires_at"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusOK || !maps.Equal(answer.Values, map[string]string{tailnetName: tokens[projected]}) {
			t.Fatalf("the release = %d %s, want the token of the file's present content", status, body)
		}
		if end := answer.ValueExpiresAt[tailnetName]; end.Before(before.Add(tailnetLifetime*time.Second)) || end.After(after.Add(tailnetLifetime*time.Second)) {
			t.Errorf("the token's end = %s, want %d seconds after its exchange, between %s and %s", end, tailnetLifetime, before, after)
		}
	}
	broker.AwaitRecord(t, requests.MintMessage, map[string]any{"secret": tailnetName, "type": policy.TypeTailscaleFederation, "client_id": tailnetClient})

	refused := func(why string) {
		t.Helper()
		status, body := release()
		if status != http.StatusBadGateway || !strings.Contains(string(body), "MINT_FAILED") {
			t.Errorf("the release with %s = %d %s, want 502 MINT_FAILED", why, status, body)
		}
		for _, secret := range []string{first, second, tokens[first], tokens[second]} {
			if strings.Contains(string(body), secret) {
				t.Errorf("the refusal with %s holds the secret %s", why, secret)
			}
		}
	}
	exchange.refuses.Store(true)
	refused("a refused exchange")
	exchange.refuses.Store(false)
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	refused("no token file")

	awaitLogCaughtUp(t, broker.brokerProcess)
	for _, secret := range []string{first, second, tokens[first], tokens[second]} {
		if strings.Contains(broker.Log(), secret) {
			t.Errorf("the broker's log holds the secret %s", secret)
		}
	}
}
