package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const exampleVMAccount = "example-fleet@example-project.iam.gserviceaccount.com"

func vmConfig(t *testing.T, cluster, audience string) config.Config {
	t.Helper()
	return vmConfigWith(t, cluster, audience, nil)
}

func vmConfigWith(t *testing.T, cluster, audience string, extra map[string]string) config.Config {
	t.Helper()
	env := map[string]string{
		"BROKER_DATABASE_URL":              "postgres://unused",
		"BROKER_PUBLIC_URL":                "https://secrets.internal.example",
		"BROKER_MACHINE_LOGIN_URL":         "https://dispatch.example/credentials/machine",
		"BROKER_SECRETS_PREFIX":            testSecretsPrefix,
		"BROKER_SECRETS_KMS_KEY_ARN":       testSecretsKMSKeyARN,
		"BROKER_K8S_OIDC_ISSUER":           cluster,
		"BROKER_K8S_OIDC_AUDIENCE":         "example-broker-pod",
		"BROKER_SERVICES":                  "example-service=system:serviceaccount:example:example-sa",
		"BROKER_SIGNIN_ISSUER":             testSignInIssuer,
		"BROKER_SIGNIN_CLIENT_ID":          ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN":             ciphertest.SignInDomain,
	}
	if audience != "" {
		env["BROKER_GOOGLE_OIDC_AUDIENCE"] = audience
		env["BROKER_VM_SERVICES"] = "example-fleet=" + exampleVMAccount
		env["BROKER_VM_PROJECTS"] = exampleVMAccount + "=example-project"
		env["BROKER_VM_INSTANCES"] = exampleVMAccount + "=example-vm-*"
	}
	for name, value := range extra {
		env[name] = value
	}
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestTheEnrollmentServiceReadsTheMachineServicesFromThePolicy(t *testing.T) {
	t.Parallel()
	cfg := vmConfig(t, localCluster(t).URL(), "example-vm-audience")
	if listing, listed := openIdentities(t, cfg).Policy().Listed("google:" + exampleVMAccount); !listed || listing.Service != "example-fleet" {
		t.Fatalf("the policy's listing of %s = %+v, %t; want it listed for example-fleet", exampleVMAccount, listing, listed)
	}
	loader := policyLoader(cfg, nil, memory.New(), policy.Profiles{}, metrics.New(), nil, secrets.GitHubApp{})
	if got, want := loader.Attribution.ServicesByAccount, map[string]string{"system:serviceaccount:example:example-sa": "example-service"}; !maps.Equal(got, want) {
		t.Fatalf("the policy the request Machine decides under attributes the accounts %v, want %v", got, want)
	}
}

func openIdentities(t *testing.T, cfg config.Config) *identity.Registry {
	t.Helper()
	identities, err := identityboot.Open(t.Context(), cfg.Identity, func(_ context.Context, issuer string) (*oidc.Keys, error) {
		return oidc.NewKeysAt(issuer + "/keys"), nil
	})
	if err != nil {
		t.Fatalf("identityboot.Open: %v", err)
	}
	return identities.Registry
}

func localCluster(t *testing.T) *oidctest.Issuer {
	t.Helper()
	cluster := oidctest.New(t)
	cluster.PublishKey(t, "cluster-key")
	return cluster
}

// If this test fails because it is brittle, delete it.
func TestTheRequestMachineCarriesWhoIsResponsible(t *testing.T) {
	t.Parallel()
	const otherAccount = "example-other@example-project.iam.gserviceaccount.com"
	cfg := vmConfigWith(t, localCluster(t).URL(), "example-vm-audience", map[string]string{
		"BROKER_VM_SERVICES":          "example-fleet=" + exampleVMAccount + " example-fleet=" + otherAccount,
		"BROKER_VM_EXCHANGE_ACCOUNTS": exampleVMAccount + "=ACME=ada@example.com",
	})
	off, err := judgeDispatch(cfg.JudgeDispatchSettings, cfg.PublicURL, nil, nil)
	if err != nil || off == nil || off.reader != nil {
		t.Fatalf("judgeDispatch = %#v, %v with no BROKER_JUDGE_DISPATCH_URL; want a holder with no reader", off, err)
	}
	listed := openIdentities(t, cfg).Policy()
	for account, want := range map[string]string{exampleVMAccount: "ada@example.com", otherAccount: ""} {
		if person, _, _ := listed.MappedProjects("google:" + account); person != want {
			t.Fatalf("the policy's person of %s = %q, want %q", account, person, want)
		}
	}
	m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, off.reader, nil)
	if m.Assignees != nil {
		t.Fatalf("request Machine's Assignees = %#v with no BROKER_JUDGE_DISPATCH_URL; want none", m.Assignees)
	}

	cfg.JudgeDispatchURL = "https://dispatch.internal.example"
	cfg.JudgeDispatchExchangeTokenFile = filepath.Join(t.TempDir(), "exchange-token")
	if failed, err := judgeDispatch(cfg.JudgeDispatchSettings, cfg.PublicURL, nil, nil); err == nil || failed != nil {
		t.Fatalf("judgeDispatch with no local exchange = %#v, %v; want refusal", failed, err)
	}
	dispatch, err := judgeDispatch(cfg.JudgeDispatchSettings, cfg.PublicURL, localJudgeExchange{handler: http.NewServeMux()}, nil)
	if err != nil || dispatch == nil || dispatch.reader == nil || dispatch.reader.BaseURL != cfg.JudgeDispatchURL || dispatch.reader.HTTP == nil {
		t.Fatalf("judgeDispatch = %#v, %v; want a read of Dispatch at %s", dispatch, err, cfg.JudgeDispatchURL)
	}
	m = newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, dispatch.reader, nil)
	if got, ok := m.Assignees.(*judge.Dispatch); !ok || got != dispatch.reader {
		t.Fatalf("request Machine's Assignees = %#v; want the one read of Dispatch judgeDispatch built, %p", m.Assignees, dispatch.reader)
	}
}

func TestThePolicyServesTheVMServicesSecrets(t *testing.T) {
	t.Parallel()
	if got, want := serviceNames(vmConfig(t, "https://cluster.example", "example-vm-audience")), []string{"example-fleet", "example-service"}; !slices.Equal(got, want) {
		t.Fatalf("serviceNames = %v, want %v", got, want)
	}
	if got, want := serviceNames(vmConfig(t, "https://cluster.example", "")), []string{"example-service"}; !slices.Equal(got, want) {
		t.Fatalf("serviceNames with no VM service = %v, want %v", got, want)
	}
}

func TestDeviceSignInWithNoVMServicesIsRefusedAtBoot(t *testing.T) {
	t.Parallel()
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_GOOGLE_OIDC_AUDIENCE=example-vm-audience",
		"BROKER_SIGNIN_DEVICE_AUDIENCE=not-a-secret-device-client",
		"BROKER_API_ACCOUNTS=listener=google:"+listenerVMAccount,
	)
	if !strings.Contains(out, "BROKER_SIGNIN_DEVICE_AUDIENCE needs BROKER_VM_SERVICES") {
		t.Fatalf("broker refused, but not naming the device sign-in's missing VM services: %s", out)
	}
}

func TestAGoogleAudienceWithNoGoogleCallerIsRefusedAtBoot(t *testing.T) {
	t.Parallel()
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_GOOGLE_OIDC_AUDIENCE=example-vm-audience",
	)
	if !strings.Contains(out, "BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller: a google: entry in BROKER_API_ACCOUNTS or BROKER_NATS_HOLD_READERS, a VM service in BROKER_VM_SERVICES or a google: edge-listener entry in BROKER_NATS_SERVICES") {
		t.Fatalf("broker refused, but not naming the audience's missing Google caller: %s", out)
	}
}

// If this test fails because it is brittle, delete it.
func TestWithNoGoogleAudienceTheBootLogHoldsNoGoogleLine(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	issuer.PublishKey(t, "signing-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
	}})
	for _, never := range []string{google.DefaultIssuer, "google machine identity"} {
		if strings.Contains(broker.Boot, never) {
			t.Fatalf("boot log with no Google audience holds %q:\n%s", never, broker.Boot)
		}
	}
}

func TestTheSettingsNameOnlyAnAudienceAMachineCanTradeFor(t *testing.T) {
	t.Parallel()
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	google.PublishKey(t, "google-key")
	published := func(t *testing.T, env []string) (string, bool) {
		t.Helper()
		broker := startBroker(t, brokerOptions{Env: env})
		broker.Await(t, "token exchange")
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+broker.Addr+"/v1/settings", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := brokerHTTP.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var settings map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&settings); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/settings = %d, %v", resp.StatusCode, err)
		}
		if kubernetes, named := settings["kubernetes_exchange_audience"]; named {
			t.Fatalf("GET /v1/settings names the Kubernetes exchange audience %v; want none, since a pod's trade mints no launcher credential", kubernetes)
		}
		audience, ok := settings["google_exchange_audience"].(string)
		return audience, ok
	}

	listed := googleExchangeEnv(t, storetest.URL(t), cluster, github, google, longAccessSeconds)
	if !slices.Contains(listed, "BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience) {
		t.Fatalf("the broker's settings name no BROKER_EXCHANGE_K8S_AUDIENCE, so this row could not see it published: %v", listed)
	}
	if audience, ok := published(t, listed); !ok || audience != machineAudience {
		t.Fatalf("a broker listing VM services publishes google_exchange_audience %q (%v); want %q", audience, ok, machineAudience)
	}

	apiCallerOnly := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds),
		"BROKER_GOOGLE_OIDC_ISSUER="+google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE="+machineAudience,
		"BROKER_API_ACCOUNTS=dispatch="+apiAccount+" listener=google:"+listenerVMAccount)
	for _, setting := range []string{"BROKER_VM_SERVICES", "BROKER_VM_PROJECTS", "BROKER_VM_INSTANCES", "BROKER_VM_EXCHANGE_ACCOUNTS"} {
		apiCallerOnly = append(apiCallerOnly, setting+"=")
	}
	if audience, ok := published(t, apiCallerOnly); ok {
		t.Fatalf("a broker whose only Google caller is an API account publishes google_exchange_audience %q; want none, since no machine can trade a token there", audience)
	}
}

func TestBrokerStartsWithADeferredGoogleMachineIntrospector(t *testing.T) {
	t.Parallel()
	const (
		active       = "example-active@example-project.iam.gserviceaccount.com"
		deferred     = "example-deferred@example-project.iam.gserviceaccount.com"
		added        = "example-added@example-project.iam.gserviceaccount.com"
		fixedSession = "example-fixed-session"
	)
	databaseURL := storetest.URL(t)
	binary := buildBroker(t)
	issuer := oidctest.New(t)
	issuer.PublishKey(t, "google-key")
	secretsFile := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": []}`))
	candidateSettings := settingsFile(t, binary, map[string]string{
		"BROKER_SECRETS_STORE":       "memory",
		"BROKER_SECRETS_PREFIX":      testSecretsPrefix,
		"BROKER_MEMORY_SECRETS_FILE": secretsFile,
		"BROKER_VM_SERVICES":         "example-fleet=" + deferred + " example-added=" + added,
	})
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secretsFile,
		"BROKER_PROFILES_FILE=" + profilesFile(t, `{"generation": 1, "profiles": []}`),
		"BROKER_CANDIDATE_PROFILES_FILE=" + profilesFile(t, `{"generation": 2, "profiles": []}`),
		"BROKER_CANDIDATE_POLICY_SETTINGS_FILE=" + candidateSettings,
		"BROKER_GOOGLE_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=example-vm-audience",
		"BROKER_VM_SERVICES=example-fleet=" + active,
		"BROKER_VM_EXCHANGE_ACCOUNTS=" + active + "=EXAMPLE=ada@example.com=" + fixedSession +
			" " + deferred + "=EXAMPLE=ada@example.com=" + fixedSession + " " + added + "=EXAMPLE=ada@example.com",
		"BROKER_EXCHANGE_INTROSPECTORS=google:" + active + "=nats google:" + deferred + "=nats google:" + added + "=nats",
	}})
	log := testwait.Until(t, "the broker to finish OAuth startup", func() (string, bool) {
		log := broker.Log()
		if faults := recordsWith(log, "broker: fatal", nil); len(faults) != 0 {
			t.Fatalf("broker failed before it could serve: %v", faults)
		}
		return log, len(recordsWith(log, "machine login device grant", nil)) != 0
	})
	requireHealthy(t, broker.Addr)
	if warning := recordsWith(log, candidateFixedMessage, nil); !strings.Contains(log, "BROKER_VM_SERVICES="+deferred) || len(warning) != 1 {
		t.Fatalf("boot did not defer the replacement machine %s:\n%s", deferred, log)
	}
	got := map[string]string{}
	for _, binding := range recordsWith(log, "introspection binding", nil) {
		account, _ := binding["account"].(string)
		readers, _ := binding["introspectors"].(string)
		got[account] = readers
	}
	want := map[string]string{active: "nats", added: "nats"}
	if !maps.Equal(got, want) {
		t.Errorf("process introspectors = %v, want %v", got, want)
	}
}
