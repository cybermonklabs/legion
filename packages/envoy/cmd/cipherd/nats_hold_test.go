//go:build unix

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	operatorKey, signingKey := holdKeyText(t)
	broker := startBroker(t, brokerOptions{Env: append(calloutSeedEnv(t, keys),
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
		"BROKER_NATS_SERVICES=operator/-/*="+operatorAccount+" listener/example-hub/*="+listenerAccount,
		"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
		"BROKER_NATS_HOLD_READ=true",
		"BROKER_NATS_HOLD_SIGNING_KEYS="+signingKey,
	)})
	base := "http://" + broker.Addr
	broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	natsToken := func(account string) string {
		claims := issuer.Claims(account, natsAudience)
		now := time.Now()
		claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
		return issuer.Mint(t, signer, claims)
	}
	connectListener := func() (*nats.Conn, error) {
		return nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, natsToken(listenerAccount)), nats.NoReconnect(), nats.Timeout(5*time.Second))
	}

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

	t.Log("--- the secrets broker serves a pod its grant meanwhile")
	pods := testPods(t, base, podclient.IssuerTokens(t, issuer, signer, podAudience))
	pod := pods.Enroll(pods.LogIn(service, loginAccount), "pod-a", podAccount)
	reply := pods.Ask(pod, secretName)
	if reply.State != "granted" || reply.GrantID == nil {
		t.Fatalf("the pod's request = %+v, want granted at once", reply)
	}
	if values := pods.Values(pod, *reply.GrantID); values[secretName] != secretValue {
		t.Fatalf("the pod's grant values = %v, want %s=%s", values, secretName, secretValue)
	}

	signed := func(method, path string, lines func(signedAt time.Time) []string, fields map[string]any) {
		t.Helper()
		signedAt := time.Now().UTC().Truncate(time.Microsecond)
		sig, err := signedrecord.Sign(operatorKey, lines(signedAt))
		if err != nil {
			t.Fatal(err)
		}
		fields["signed_at"], fields["sig"] = signedAt.Format(time.RFC3339Nano), sig
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(testwait.Context(t), method, base+path, bytes.NewReader(body))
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
			t.Fatalf("read %s %s: %v", method, path, err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s %s = %d %s, want 200", method, path, response.StatusCode, answer)
		}
	}
	t.Log("--- the operator restores the first row, released at gen 1")
	signed(http.MethodPost, "/v1/nats-hold/restore", func(at time.Time) []string { return signedrecord.HoldRow(1, "released", "", at) },
		map[string]any{"gen": 1, "phase": "released", "hold_id": "", "reason": "the first row"})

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

	t.Log("--- the operator writes the retirement key from the open window's own connection alone")
	writes := func(name string) bool {
		t.Helper()
		conn, err := nats.Connect(hub, nats.Name(name), nats.UserInfo(natscred.ServiceUser, natsToken(operatorAccount)), nats.NoReconnect(), nats.Timeout(5*time.Second))
		if err != nil {
			t.Fatalf("connect the operator as %q: %v", name, err)
		}
		defer conn.Close()
		if err := conn.Publish("$KV.envoy_retirements.legacy-relay", nil); err != nil {
			t.Fatal(err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		return !errors.Is(conn.LastError(), nats.ErrPermissionViolation)
	}
	writer := natscred.RetirementWriterName(1)
	if writes(writer) {
		t.Fatal("the operator writes the retirement key with no window open")
	}
	signed(http.MethodPut, "/v1/nats-hold/retirement-window", func(at time.Time) []string { return signedrecord.RetirementWindow(1, "open", at) },
		map[string]any{"expected_gen": 0, "state": "open"})
	if !writes(writer) || writes("envoy-infra hold") {
		t.Fatal("in the open window the hub took the key's write from another operator connection, or refused its writer's")
	}
}
