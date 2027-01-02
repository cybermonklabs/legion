//go:build unix

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/config"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func calloutSeedEnv(t *testing.T, keys testnats.CalloutKeys) []string {
	t.Helper()
	dir := t.TempDir()
	env := []string{
		"BROKER_NATS_LEGION_PROJECTS=FIXTURE EXAMPLE",
		"BROKER_NATS_LISTENER_MACHINE_IDS=example-hub fixture-listener",
	}
	for _, seed := range []struct{ setting, name, seed string }{
		{"BROKER_NATS_SEED_FILE", "service.seed", keys.ServiceSeed},
		{"BROKER_NATS_ISSUER_SEED_FILE", "issuer.seed", keys.IssuerSeed},
		{"BROKER_NATS_XKEY_SEED_FILE", "xkey.seed", keys.XKeySeed},
	} {
		path := filepath.Join(dir, seed.name)
		if err := os.WriteFile(path, []byte(seed.seed), 0o600); err != nil {
			t.Fatal(err)
		}
		env = append(env, seed.setting+"="+path)
	}
	return env
}

func holdKeyText(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return private, base64.RawURLEncoding.EncodeToString(public)
}

func TestTheStartRefusesTheHoldReadWithoutItsOperator(t *testing.T) {
	t.Parallel()
	const (
		listener = "listener/example-hub/*=system:serviceaccount:example-ns:example-listener"
		operator = "operator/-/*=system:serviceaccount:envoy-operator:envoy-operator"
	)
	key := []ed25519.PublicKey{make(ed25519.PublicKey, ed25519.PublicKeySize)}
	parse := func(raw string) []config.NATSService {
		services, err := config.ParseNATSServices(raw, identityboot.Settings{})
		if err != nil {
			t.Fatal(err)
		}
		return services
	}
	for _, row := range []struct {
		name     string
		nats     config.NATSCallout
		names    []string
		refused  bool
		notNames []string
	}{
		{"no operator entry", config.NATSCallout{HoldRead: true, Services: parse(listener), HoldSigningKeys: key},
			[]string{"BROKER_NATS_HOLD_READ", "BROKER_NATS_SERVICES"}, true, []string{"BROKER_NATS_HOLD_SIGNING_KEYS"}},
		{"no signing key", config.NATSCallout{HoldRead: true, Services: parse(listener + " " + operator)},
			[]string{"BROKER_NATS_HOLD_READ", "BROKER_NATS_HOLD_SIGNING_KEYS"}, true, []string{"BROKER_NATS_SERVICES"}},
		{"neither", config.NATSCallout{HoldRead: true},
			[]string{"BROKER_NATS_HOLD_READ", "BROKER_NATS_SERVICES", "BROKER_NATS_HOLD_SIGNING_KEYS"}, true, nil},
		{"both", config.NATSCallout{HoldRead: true, Services: parse(operator), HoldSigningKeys: key}, nil, false, nil},
		{"the switch off", config.NATSCallout{Services: parse(listener)}, nil, false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := refuseHoldReadWithoutOperator(config.Config{NATS: row.nats})
			if (err != nil) != row.refused {
				t.Fatalf("refuseHoldReadWithoutOperator = %v, want refused %v", err, row.refused)
			}
			for _, name := range row.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q does not name %s", err, name)
				}
			}
			for _, name := range row.notNames {
				if strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q names %s, which is not what is missing", err, name)
				}
			}
		})
	}

	t.Run("the binary", func(t *testing.T) {
		_, signingKey := holdKeyText(t)
		out := runRefusedBroker(t, buildBroker(t), append(calloutSeedEnv(t, testnats.NewCalloutKeys(t)),
			"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
			"BROKER_PUBLIC_URL=https://secrets.internal.example",
			"BROKER_NATS_URLS=nats://hub.example:4222",
			"BROKER_NATS_SERVICES="+listener,
			"BROKER_NATS_HOLD_READ=true",
			"BROKER_NATS_HOLD_SIGNING_KEYS="+signingKey,
		)...)
		refusals := recordsWith(out, "broker: fatal", nil)
		if len(refusals) != 1 {
			t.Fatalf("the broker logged %d %q lines, want one:\n%s", len(refusals), "broker: fatal", out)
		}
		refusal, _ := refusals[0]["error"].(string)
		if !strings.Contains(refusal, "BROKER_NATS_HOLD_READ") || !strings.Contains(refusal, "BROKER_NATS_SERVICES") {
			t.Fatalf("the broker refused with %q, want a refusal naming BROKER_NATS_HOLD_READ and BROKER_NATS_SERVICES", refusal)
		}
	})
}

// The hub asks any process that is subscribed. One whose generation waits for its activation serves
// nobody, and may still be refused, so it must not be asked. The control is the process beside it,
// which serves, and is asked about the same connection.
func TestTheHubAsksNoProcessThatWaitsForItsActivation(t *testing.T) {
	t.Parallel()
	const (
		service         = "example-service"
		listenerAccount = "system:serviceaccount:example-ns:example-listener"
	)
	issuer := oidctest.New(t)
	issuer.PublishKey(t, "signing-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": [
		{"name": "`+testSecretsPrefix+`service-key", "tags": {"owner": "`+service+`", "tier": "agent"}, "value": "service-value"}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	env := []string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
		"BROKER_SERVICE_LOGINS=" + service + "=system:serviceaccount:example-system:example-service-login",
		"BROKER_SERVICES=" + service + "=system:serviceaccount:example:example-worker",
	}
	atHub := slices.Concat(env, calloutSeedEnv(t, keys), []string{
		"BROKER_NATS_URLS=" + hub,
		"BROKER_NATS_SERVICES=listener/example-hub/*=" + listenerAccount,
		"BROKER_NATS_K8S_AUDIENCE=envoy-nats",
	})
	first := emptyProfilesAt(t, 1)
	connect := func() {
		t.Helper()
		if err := connectService(t, hub, natscred.ServiceUser, "no-token"); err == nil {
			t.Fatal("the hub admitted a connection that presents no token")
		}
	}
	decided := func(p *brokerProcess) (n float64) {
		t.Helper()
		for _, value := range scrapeMetric(t, p.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			n += value
		}
		return n
	}

	startBroker(t, brokerOptions{Env: append(slices.Clone(env), first)})
	waiting := startBroker(t, brokerOptions{NoWaitForListening: true, Env: append(slices.Clone(atHub), emptyProfilesAt(t, 2))})
	waiting.AwaitRecord(t, activationWaitMessage, nil)
	connect()

	serving := startBroker(t, brokerOptions{Env: append(slices.Clone(atHub), first)})
	serving.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	connect()
	testwait.Until(t, "the process that serves to decide about the connection", func() (float64, bool) {
		n := decided(serving)
		return n, n >= 1
	})
	if n := decided(waiting); n != 0 {
		t.Errorf("the process that waits for its activation decided about %v connections; want none:\n%s", n, waiting.Log())
	}
}

func TestTheBrokerStartsWithNoVerifiedRow(t *testing.T) {
	t.Parallel()
	const (
		podAudience     = "example-broker-pod"
		natsAudience    = "envoy-nats"
		service         = "example-service"
		loginAccount    = "system:serviceaccount:example-system:example-service-login"
		podAccount      = "system:serviceaccount:example:example-worker"
		operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
		listenerAccount = "system:serviceaccount:example-ns:example-listener"
		cutAccount      = "system:serviceaccount:example-ns:example-broker"
		secretName      = "SERVICE_KEY"
		secretValue     = "service-value"
	)
	issuer := oidctest.New(t)
	signer := issuer.PublishKey(t, "signing-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": [
		{"name": "`+testSecretsPrefix+`service-key", "tags": {"owner": "`+service+`", "tier": "agent"}, "value": "`+secretValue+`"}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	natsToken := func(account string) string {
		claims := issuer.Claims(account, natsAudience)
		now := time.Now()
		claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
		return issuer.Mint(t, signer, claims)
	}
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	operatorKey, signingKey := holdKeyText(t)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(calloutSeedEnv(t, keys),
		giveUp,
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+podAudience,
		"BROKER_SERVICE_LOGINS="+service+"="+loginAccount,
		"BROKER_SERVICES="+service+"="+podAccount,
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_SERVICES=operator/-/*="+operatorAccount+" listener/example-hub/*="+listenerAccount+" connection-cut/-/*="+cutAccount,
		"BROKER_NATS_SERVER_NAMES=example-hub-0",
		natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(natsToken(cutAccount))),
		"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
		"BROKER_NATS_HOLD_READ=true",
		"BROKER_NATS_HOLD_SIGNING_KEYS="+signingKey,
	)})
	base := "http://" + broker.Addr
	broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	connectListener := func() (*nats.Conn, error) {
		return nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, natsToken(listenerAccount)), nats.NoReconnect(), nats.Timeout(5*time.Second))
	}

	// A callout decision reads the key set within natscallout's 1.5 s decideBudget, so the pod's
	// token login reads the issuer's keys first, on the test's give-up.
	pods := testPods(t, base, podclient.IssuerTokens(t, issuer, signer, podAudience))
	login := pods.LogIn(service, loginAccount)

	t.Log("--- with no hold row, a listener entry is refused hold_unknown")
	if conn, err := connectListener(); err == nil {
		conn.Close()
		t.Fatal("a listener entry connected while the broker holds no hold row that verifies; want it refused hold_unknown")
	}
	testwait.Until(t, "broker_nats_callout_decisions_total to count the listener's hold_unknown refusal", func() (float64, bool) {
		var n float64
		for labels, value := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			if strings.Contains(labels, `reason="hold_unknown"`) {
				n += value
			}
		}
		return n, n >= 1
	})

	t.Log("--- with no hold row, the login that ends connections is let in")
	if err := connectService(t, hub, natscred.ConnectionCutUser, natsToken(cutAccount)); err != nil {
		t.Fatalf("the connection-cut entry was refused while the broker holds no hold row: %v", err)
	}

	t.Log("--- the secrets broker serves a pod its grant meanwhile")
	pod := pods.Enroll(login, "pod-a", podAccount)
	reply := pods.Ask(pod, secretName)
	if reply.State != "granted" || reply.GrantID == nil {
		t.Fatalf("the pod's request = %+v, want granted at once", reply)
	}
	if values := pods.Values(pod, *reply.GrantID); values[secretName] != secretValue {
		t.Fatalf("the pod's grant values = %v, want %s=%s", values, secretName, secretValue)
	}

	t.Log("--- with no hold row, the operator's read answers no_row with hold_read true")
	if status, body := newPlainBroker(broker.Addr).callAs(t, http.MethodGet, "/v1/nats-hold", natsToken(operatorAccount), "", ""); status != http.StatusNotFound || body["error"] != "no_row" || body["hold_read"] != true {
		t.Fatalf("the operator's GET /v1/nats-hold with no row = %d %v, want 404 no_row with hold_read true", status, body)
	}

	t.Log("--- the operator restores the first row, released at gen 1")
	signedAt := time.Now().UTC().Truncate(time.Microsecond)
	sig, err := signedrecord.Sign(operatorKey, signedrecord.HoldRow(1, "released", "", signedAt))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"gen": 1, "phase": "released", "hold_id": "", "reason": "the first row",
		"signed_at": signedAt.Format(time.RFC3339Nano), "sig": sig,
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, base+"/v1/nats-hold/restore", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+natsToken(operatorAccount))
	request.Header.Set("Content-Type", "application/json")
	response, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read POST /v1/nats-hold/restore: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/nats-hold/restore = %d %s, want 200", response.StatusCode, answer)
	}

	t.Log("--- the listener is admitted by the first decision after the row verifies")
	var lastErr error
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
		conn, err := connectListener()
		if err != nil {
			lastErr = err
			return false
		}
		conn.Close()
		return true
	}) {
		t.Fatalf("the listener is still refused after the operator's signed released was restored: %v", lastErr)
	}
}
