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
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// exampleVMAccount is the one VM service account these rows bind, a placeholder: no real account,
// project or instance name appears in a test.
const exampleVMAccount = "example-fleet@example-project.iam.gserviceaccount.com"

// vmConfig loads the broker's configuration with cluster as its one cluster issuer, a bare URL,
// and, when audience is set, one VM service: example-fleet, run by exampleVMAccount in
// example-project as example-vm-*.
func vmConfig(t *testing.T, cluster, audience string) config.Config {
	t.Helper()
	return vmConfigWith(t, cluster, audience, nil)
}

// vmConfigWith is vmConfig with each entry of extra set over the environment above: a test that
// lists other machines sets the settings, as a deployment does, rather than the fields they parse
// to, which the providers hold.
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

// TestTheEnrollmentServiceReadsTheMachineServicesFromThePolicy pins where the broker's
// enrollment and request decisions read BROKER_VM_SERVICES from: the identity registry's policy,
// which lists each machine's account for its service. AuthenticateLauncher reads it, without which
// a machine's own launcher credential stops authenticating at its next call, and so do the request
// decisions, without which a machine's session is never its fleet's.
func TestTheEnrollmentServiceReadsTheMachineServicesFromThePolicy(t *testing.T) {
	t.Parallel()
	cfg := vmConfig(t, localCluster(t).URL(), "example-vm-audience")
	if listing, listed := openIdentities(t, cfg).Policy().Listed("google:" + exampleVMAccount); !listed || listing.Service != "example-fleet" {
		t.Fatalf("the policy's listing of %s = %+v, %t; want it listed for example-fleet", exampleVMAccount, listing, listed)
	}
	m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if want := map[string]string{"system:serviceaccount:example:example-sa": "example-service"}; !maps.Equal(m.ServicesByAccount, want) {
		t.Fatalf("request Machine's ServicesByAccount = %v, want %v", m.ServicesByAccount, want)
	}
}

// openIdentities is the identity registry cmd/cipherd opens for cfg until t ends, its Google
// and GitHub issuers' key sets named and never read.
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

// localCluster is a cluster issuer this process serves, for a row that opens the identity
// registry, whose boot reads each cluster issuer over HTTP: a placeholder host would leave that
// read waiting on a name no resolver holds.
func localCluster(t *testing.T) *oidctest.Issuer {
	t.Helper()
	cluster := oidctest.New(t)
	cluster.PublishKey(t, "cluster-key")
	return cluster
}

// TestTheRequestMachineCarriesWhoIsResponsible pins the two things the broker hands the request
// decisions to find the person a shared secret's request is listed for: each fleet's person by
// account (BROKER_VM_EXCHANGE_ACCOUNTS, read through the identity registry's policy), an entry
// that names none naming nobody, and the broker's one read of Dispatch (judgeDispatch), which
// answers a Legion pod's issue's assignee, only where BROKER_JUDGE_DISPATCH_URL is set, and is
// the very read main gives the model judge.
// If this test fails because it is brittle, delete it.
func TestTheRequestMachineCarriesWhoIsResponsible(t *testing.T) {
	t.Parallel()
	const otherAccount = "example-other@example-project.iam.gserviceaccount.com"
	cfg := vmConfigWith(t, localCluster(t).URL(), "example-vm-audience", map[string]string{
		"BROKER_VM_SERVICES":          "example-fleet=" + exampleVMAccount + " example-fleet=" + otherAccount,
		"BROKER_VM_EXCHANGE_ACCOUNTS": exampleVMAccount + "=ACME=ada@example.com",
	})
	off, err := judgeDispatch(cfg.JudgeDispatchSettings, cfg.PublicURL, nil)
	if err != nil || off != nil {
		t.Fatalf("judgeDispatch = %#v, %v with no BROKER_JUDGE_DISPATCH_URL; want none", off, err)
	}
	policy := openIdentities(t, cfg).Policy()
	for account, want := range map[string]string{exampleVMAccount: "ada@example.com", otherAccount: ""} {
		if person, _, _ := policy.MappedProjects("google:" + account); person != want {
			t.Fatalf("the policy's person of %s = %q, want %q", account, person, want)
		}
	}
	m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, nil, off, nil)
	if m.Assignees != nil {
		t.Fatalf("request Machine's Assignees = %#v with no BROKER_JUDGE_DISPATCH_URL; want none", m.Assignees)
	}

	cfg.JudgeDispatchURL = "https://dispatch.internal.example"
	cfg.JudgeDispatchExchangeTokenFile = filepath.Join(t.TempDir(), "exchange-token")
	if failed, err := judgeDispatch(cfg.JudgeDispatchSettings, cfg.PublicURL, nil); err == nil || failed != nil {
		t.Fatalf("judgeDispatch with no local exchange = %#v, %v; want refusal", failed, err)
	}
	dispatch, err := judgeDispatch(cfg.JudgeDispatchSettings, cfg.PublicURL, localJudgeExchange{handler: http.NewServeMux()})
	if err != nil || dispatch == nil || dispatch.BaseURL != cfg.JudgeDispatchURL || dispatch.HTTP == nil {
		t.Fatalf("judgeDispatch = %#v, %v; want a read of Dispatch at %s", dispatch, err, cfg.JudgeDispatchURL)
	}
	m = newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, nil, dispatch, nil)
	if got, ok := m.Assignees.(*judge.Dispatch); !ok || got != dispatch {
		t.Fatalf("request Machine's Assignees = %#v; want the one read of Dispatch judgeDispatch built, %p", m.Assignees, dispatch)
	}
}

// TestThePolicyServesTheVMServicesSecrets: the policy loader's services are BROKER_SERVICES' and
// BROKER_VM_SERVICES', sorted and each once, so a secret a machine service owns is that
// service's and not refused as owner-tag-malformed.
func TestThePolicyServesTheVMServicesSecrets(t *testing.T) {
	t.Parallel()
	if got, want := serviceNames(vmConfig(t, "https://cluster.example", "example-vm-audience")), []string{"example-fleet", "example-service"}; !slices.Equal(got, want) {
		t.Fatalf("serviceNames = %v, want %v", got, want)
	}
	if got, want := serviceNames(vmConfig(t, "https://cluster.example", "")), []string{"example-service"}; !slices.Equal(got, want) {
		t.Fatalf("serviceNames with no VM service = %v, want %v", got, want)
	}
}

// TestDeviceSignInWithNoVMServicesIsRefusedAtBoot drives the real binary: a person's device
// sign-in needs a VM service for the machine's actor token, even when a Google API caller uses
// the same audience. The refusal comes before the broker reaches its database or binds.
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

// TestAGoogleAudienceWithNoGoogleCallerIsRefusedAtBoot drives the real binary: an audience that
// no Google caller would ever present a token for — no google: entry in BROKER_API_ACCOUNTS, no
// VM service and no google: edge-listener entry in BROKER_NATS_SERVICES — refuses the boot,
// naming the audience and all three ways to give it a caller, before the broker reaches its
// database or binds.
func TestAGoogleAudienceWithNoGoogleCallerIsRefusedAtBoot(t *testing.T) {
	t.Parallel()
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_GOOGLE_OIDC_AUDIENCE=example-vm-audience",
	)
	if !strings.Contains(out, "BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller: a google: entry in BROKER_API_ACCOUNTS, a VM service in BROKER_VM_SERVICES or a google: edge-listener entry in BROKER_NATS_SERVICES") {
		t.Fatalf("broker refused, but not naming the audience's missing Google caller: %s", out)
	}
}

// TestWithNoGoogleAudienceTheBootLogHoldsNoGoogleLine drives the real binary with the cluster's
// issuer and no Google audience: it boots, and its boot log names neither Google's issuer nor a VM
// identity line.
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

// TestTheSettingsNameOnlyAnAudienceAMachineCanTradeFor drives the real binary twice. A broker that
// lists a VM service publishes BROKER_GOOGLE_OIDC_AUDIENCE as google_exchange_audience in GET
// /v1/settings, and one whose only Google caller is an API account publishes none, since its
// exchange refuses every machine and a client that read the audience would mint, trade and be
// refused on every command. Neither names a Kubernetes exchange audience, though both set
// BROKER_EXCHANGE_K8S_AUDIENCE: a pod's trade there mints no launcher credential, so no machine
// could register a session under it.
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
