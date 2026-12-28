package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	testSecretsPrefix    = "example/agent-secrets/"
	testSecretsKMSKeyARN = "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"
)

const testSignInIssuer = "https://signin.example"

func signInClientSecretFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signin-client-secret")
	if err := os.WriteFile(path, []byte(ciphertest.SignInClientSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const testMachineLoginURL = "https://dispatch.example/credentials/machine"

// bootGatePersons is the persons source every broker these tests start reads
// (BROKER_POLICY_GATE_PERSONS), which a load that converts needs: records for a run with no
// directory account, and a group for one that has a directory, since records and a directory
// account are refused together. A test that names the setting itself overrides this, because
// productionEnv's entries come before the test's own.
const bootGatePersons = "records"

const bootGatePersonsGroup = "group:people@example.com"

func productionEnv(t *testing.T, env []string) []string {
	t.Helper()
	store := []string{"BROKER_SECRETS_KMS_KEY_ARN=" + testSecretsKMSKeyARN}
	if slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "BROKER_SECRETS_STORE=") }) {
		store = nil
	}
	persons := bootGatePersons
	if slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "BROKER_DIRECTORY_ACCOUNT=") }) {
		persons = bootGatePersonsGroup
	}
	return append(store,
		"BROKER_SECRETS_PREFIX="+testSecretsPrefix,
		"BROKER_SIGNIN_ISSUER="+testSignInIssuer,
		"BROKER_SIGNIN_CLIENT_ID="+ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE="+signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN="+ciphertest.SignInDomain,
		"BROKER_POLICY_GATE_PERSONS="+persons,
		"KUBERNETES_SERVICE_HOST=",
	)
}

func TestAnHTTPEdgeURLIsRefusedOutsideALocalRun(t *testing.T) {
	t.Parallel()
	const edgeURL, machineLoginURL = "https://edge.invalid", "https://dispatch.edge.invalid/credentials/machine"
	for _, plain := range []string{"http://edge.invalid", "HTTP://edge.invalid:8080", "ws://edge.invalid", "edge.invalid"} {
		for _, row := range []struct{ setting, edgeURL, machineLoginURL string }{
			{"BROKER_EDGE_URL", plain, machineLoginURL},
			{"BROKER_EDGE_MACHINE_LOGIN_URL", edgeURL, plain},
		} {
			err := refuseHTTPEdgeURLsInProduction(row.edgeURL, row.machineLoginURL, productionStore)
			if err == nil || !strings.HasPrefix(err.Error(), row.setting+" ") || !strings.Contains(err.Error(), "must be https in production") {
				t.Errorf("%s %s on a production store = %v, want the https refusal naming %s", row.setting, plain, err, row.setting)
			}
			if err := refuseHTTPEdgeURLsInProduction(row.edgeURL, row.machineLoginURL, localStore); err != nil {
				t.Errorf("%s %s in a local run = %v, want nil", row.setting, plain, err)
			}
		}
	}
	for _, row := range [][2]string{{edgeURL, machineLoginURL}, {"HTTPS://edge.invalid:8443", "HTTPS://dispatch.edge.invalid:8443/m"}, {"", ""}} {
		if err := refuseHTTPEdgeURLsInProduction(row[0], row[1], productionStore); err != nil {
			t.Errorf("BROKER_EDGE_URL %q and BROKER_EDGE_MACHINE_LOGIN_URL %q on a production store = %v, want nil", row[0], row[1], err)
		}
	}
}

var portZeroPublicURLs = []string{"http://127.0.0.1:0", "http://127.0.0.1:00", "http://[::1]:000", "http://localhost:0000"}

// If this test fails because it is brittle, delete it.
func TestPortZeroPublicURLRefusedInProduction(t *testing.T) {
	t.Parallel()
	for _, publicURL := range portZeroPublicURLs {
		err := refusePortZeroPublicURLInProduction(publicURL, productionStore)
		if err == nil {
			t.Errorf("BROKER_PUBLIC_URL %s on a production store: want an error, got nil", publicURL)
			continue
		}
		want := "BROKER_PUBLIC_URL " + strconv.Quote(publicURL) + ": port 0 is never dialable in production (BROKER_SECRETS_STORE=aws-secrets-manager is no development store); only a local run may use it as dev-broker.sh's derive-from-bind convention"
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	}
}

func TestPortZeroPublicURLIsFineForALocalRun(t *testing.T) {
	t.Parallel()
	for _, publicURL := range portZeroPublicURLs {
		if err := refusePortZeroPublicURLInProduction(publicURL, localStore); err != nil {
			t.Errorf("BROKER_PUBLIC_URL %s on the memory store: want nil, got %v", publicURL, err)
		}
	}
}

func TestNonZeroPortPublicURLIsFineInProduction(t *testing.T) {
	t.Parallel()
	for _, publicURL := range []string{"https://broker.invalid", "https://broker.invalid:443", "http://127.0.0.1:010", "http://127.0.0.1:"} {
		if err := refusePortZeroPublicURLInProduction(publicURL, productionStore); err != nil {
			t.Errorf("BROKER_PUBLIC_URL %s: want nil, got %v", publicURL, err)
		}
	}
}

func TestThePublicURLsPortIsReadAsTheBindReadsIt(t *testing.T) {
	t.Parallel()
	for _, publicURL := range portZeroPublicURLs {
		if !publicURLPortZero(publicURL) {
			t.Errorf("publicURLPortZero(%q) = false, want true: the bind reads that port as 0", publicURL)
		}
	}
	for _, publicURL := range []string{"https://broker.invalid", "https://broker.invalid:443", "http://127.0.0.1:010", "http://127.0.0.1:", "http://127.0.0.1:%30", "://no-scheme"} {
		if publicURLPortZero(publicURL) {
			t.Errorf("publicURLPortZero(%q) = true, want false", publicURL)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWaitLimitEndsInsideTheRequestDeadline(t *testing.T) {
	t.Parallel()
	if limit := time.Duration(record.MaxRequestWaitSeconds) * time.Second; limit >= requestDeadline {
		t.Fatalf("record.MaxRequestWaitSeconds is %s, want under requestDeadline (%s)", limit, requestDeadline)
	}
}

func airlockTestSettings() []struct {
	name string
	cfg  func(*config.Config)
	env  string
	with []string
} {
	margin := time.Duration(0)
	pool := []string{"BROKER_PROXY_CA_POOL=" + testProxyPool}
	return []struct {
		name string
		cfg  func(*config.Config)
		env  string
		with []string
	}{
		{"BROKER_AIRLOCK_TEST_GITHUB_API_BASE", func(c *config.Config) { c.AirlockTestGitHubAPIBase = "http://127.0.0.1:18080" }, "http://127.0.0.1:18080", nil},
		{"BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL", func(c *config.Config) { c.AirlockTestGoogleTokenURL = "http://127.0.0.1:18081/token" }, "http://127.0.0.1:18081/token", nil},
		{"BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL", func(c *config.Config) { c.AirlockTestAnthropicTokenURL = "http://127.0.0.1:18082/v1/oauth/token" }, "http://127.0.0.1:18082/v1/oauth/token", nil},
		{"BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL", func(c *config.Config) { c.AirlockTestIAMCredentialsURL = "http://127.0.0.1:18083" }, "http://127.0.0.1:18083", nil},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS", func(c *config.Config) { c.AirlockTestKubernetesAddress = "127.0.0.1:18085" }, "127.0.0.1:18085", nil},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE", func(c *config.Config) { c.AirlockTestKubernetesTokenFile = "/run/stack/kubernetes/token" }, "/run/stack/kubernetes/token", nil},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE", func(c *config.Config) { c.AirlockTestKubernetesCAFile = "/run/stack/kubernetes/ca.crt" }, "/run/stack/kubernetes/ca.crt", nil},
		{"BROKER_AIRLOCK_TEST_DIAL_ALLOW", func(c *config.Config) { c.AirlockTestDialAllow = []string{"s.airlock.test:443"} }, "s.airlock.test:443", nil},
		{"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE", func(c *config.Config) { c.AirlockTestUpstreamCAFile = "/run/airlock/ca.crt" }, "/run/airlock/ca.crt", nil},
		{"BROKER_AIRLOCK_TEST_RESOLVE", func(c *config.Config) {
			c.AirlockTestResolve = map[string]netip.Addr{"s.airlock.test": netip.MustParseAddr("127.0.0.1")}
		}, "s.airlock.test=127.0.0.1", nil},
		{"BROKER_AIRLOCK_TEST_KEEP_VALUES", func(c *config.Config) { c.AirlockTestKeepValues = true }, "true", nil},
		{"BROKER_AIRLOCK_TEST_NO_KIND", func(c *config.Config) { c.AirlockTestNoKind = true }, "true", nil},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", func(c *config.Config) { c.AirlockTestAzureAuthority = "microsoft.airlock.test" }, "microsoft.airlock.test", nil},
		{"BROKER_AIRLOCK_TEST_GITHUB_API_HOST", func(c *config.Config) { c.AirlockTestGitHubAPIHost = "api.github.test" }, "api.github.test", nil},
		{"BROKER_RESULT_GRANT_TEST_SECONDS", func(c *config.Config) { c.ResultGrantTestSeconds = 2 }, "2", nil},
		{"BROKER_TEST_SECOND", func(c *config.Config) { c.TestSecond = 50 * time.Millisecond }, "50ms", nil},
		{"BROKER_TEST_GIVE_UP", func(c *config.Config) { c.TestGiveUp = clock.DeadlineAt(time.Time{}, false) }, "none", nil},
		{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", func(c *config.Config) { c.ProjectAccessTestFailureTTL = 50 * time.Millisecond }, "50ms", []string{"BROKER_PROJECT_ACCESS_URL=http://127.0.0.1:18084", "BROKER_PROJECT_ACCESS_TOKEN_FILE=/run/stack/token"}},
		{"BROKER_PROXY_TEST_CA_URL", func(c *config.Config) { c.ProxyTestCAURL = "http://127.0.0.1:18082" }, "http://127.0.0.1:18082", pool},
		{"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE", func(c *config.Config) { c.ProxyTestClockOffsetFile = "/run/stack/clock-offset" }, "/run/stack/clock-offset", nil},
		{"BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE", func(c *config.Config) {
			c.IntrospectionTestClockOffsetFile = "/run/stack/introspection-clock-offset"
		}, "/run/stack/introspection-clock-offset", nil},
		{"BROKER_PROXY_TEST_RENEWAL_MARGIN", func(c *config.Config) { c.ProxyTestRenewalMargin = &margin }, "0s", pool},
		{"BROKER_JUDGE_TEST_SKIP_CHECKS", func(c *config.Config) { c.JudgeTestSkipChecks = true }, "true", nil},
	}
}

func TestEachAirlockTestSettingIsRefusedInProduction(t *testing.T) {
	t.Parallel()
	for _, setting := range airlockTestSettings() {
		var cfg config.Config
		setting.cfg(&cfg)
		err := refuseAirlockTestSettingsInProduction(cfg, productionStore)
		if err == nil {
			t.Errorf("%s set on a production store: want an error, got nil", setting.name)
			continue
		}
		if !strings.Contains(err.Error(), setting.name) || !strings.Contains(err.Error(), "BROKER_SECRETS_STORE=aws-secrets-manager is no development store") {
			t.Errorf("%s set: error = %q; want it to name the setting and that the store is no development store", setting.name, err)
		}
	}
}

func TestEveryAirlockTestSettingIsFineForALocalRun(t *testing.T) {
	t.Parallel()
	var cfg config.Config
	for _, setting := range airlockTestSettings() {
		setting.cfg(&cfg)
	}
	if err := refuseAirlockTestSettingsInProduction(cfg, localStore); err != nil {
		t.Fatalf("all test settings on the memory store: want nil, got %v", err)
	}
	if err := refuseAirlockTestSettingsInProduction(config.Config{}, productionStore); err != nil {
		t.Fatalf("a production start naming none of them: want nil, got %v", err)
	}
}

var productionStore, localStore secretstore.Backend = aws.Backend{}, memory.Backend{}

func awsSecretsConfig(t *testing.T, prefix string) secretstore.Config {
	t.Helper()
	cfg, err := aws.Backend{}.ParseConfig(prefix, func(name string) string {
		return map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": testSecretsKMSKeyARN}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestMainRefusesAnAirlockTestSettingInProduction(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, setting := range airlockTestSettings() {
		t.Run(setting.name, func(t *testing.T) {
			out := runRefusedBroker(t, binary, append([]string{
				"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
				"BROKER_PUBLIC_URL=https://secrets.internal.example",
				setting.name + "=" + setting.env,
			}, setting.with...)...)
			if !strings.Contains(out, setting.name) || !strings.Contains(out, "local stack") {
				t.Fatalf("broker refused, but its output does not name %s as a local-stack setting: %s", setting.name, out)
			}
		})
	}
}

func TestBrokerSchedulersUseTheConfiguredTimeUnit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		cfg            config.Config
		wantSweep      time.Duration
		wantClock      time.Duration
		wantNotServing time.Duration
	}{
		{
			name:           "unset keeps seconds",
			cfg:            config.Config{SweepSeconds: 5},
			wantSweep:      5 * time.Second,
			wantClock:      5 * time.Second,
			wantNotServing: 15 * time.Second,
		},
		{
			name:           "50ms scales sweeper, clock and not-serving threshold",
			cfg:            config.Config{TestSecond: 50 * time.Millisecond, SweepSeconds: 1},
			wantSweep:      50 * time.Millisecond,
			wantClock:      50 * time.Millisecond,
			wantNotServing: 150 * time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sweeper := newBrokerSweeper(tc.cfg, nil, nil, nil, nil, nil)
			if sweeper.Interval != tc.wantSweep {
				t.Errorf("newBrokerSweeper().Interval = %s, want %s", sweeper.Interval, tc.wantSweep)
			}
			clock := newServingClock(tc.cfg, nil, nil)
			if clock.Interval != tc.wantClock {
				t.Errorf("newServingClock().Interval = %s, want %s", clock.Interval, tc.wantClock)
			}
			if clock.NotServingAfter != tc.wantNotServing {
				t.Errorf("newServingClock().NotServingAfter = %s, want %s", clock.NotServingAfter, tc.wantNotServing)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRequestMachineCarriesTheServicesByAccount(t *testing.T) {
	t.Parallel()
	secretFile := signInClientSecretFile(t)
	cfg, err := config.Load(func(name string) string {
		return map[string]string{
			"BROKER_DATABASE_URL":              "postgres://unused",
			"BROKER_PUBLIC_URL":                "https://secrets.internal.example",
			"BROKER_MACHINE_LOGIN_URL":         "https://dispatch.example/credentials/machine",
			"BROKER_SERVICES":                  "example-service=system:serviceaccount:example:example-sa example-service=system:serviceaccount:example:another-sa",
			"BROKER_SECRETS_PREFIX":            "example/agent-secrets/",
			"BROKER_SECRETS_KMS_KEY_ARN":       "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
			"BROKER_SIGNIN_ISSUER":             testSignInIssuer,
			"BROKER_SIGNIN_CLIENT_ID":          ciphertest.SignInClientID,
			"BROKER_SIGNIN_CLIENT_SECRET_FILE": secretFile,
			"BROKER_SIGNIN_DOMAIN":             ciphertest.SignInDomain,
			"BROKER_POLICY_GATE_PERSONS":       bootGatePersons,
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"system:serviceaccount:example:example-sa": "example-service",
		"system:serviceaccount:example:another-sa": "example-service",
	}
	loader := policyLoader(cfg, nil, memory.New(), policy.Profiles{}, metrics.New(), nil, secrets.GitHubApp{}, nil, noGateSettings)
	if got := loader.Attribution.ServicesByAccount; !maps.Equal(got, want) {
		t.Fatalf("the policy the request Machine decides under attributes the accounts %v, want %v", got, want)
	}
	m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	for _, secretType := range policy.Types {
		if m.Minters[secretType].Mint == nil {
			t.Errorf("request Machine has no minter for type %q, which the policy serves", secretType)
		}
		if m.Minters[secretType].Metadata == nil {
			t.Errorf("request Machine has no metadata reader for type %q, which the policy serves", secretType)
		}
	}
	if len(m.Minters) != len(policy.Types) {
		t.Errorf("request Machine has %d minters for %d types: %v", len(m.Minters), len(policy.Types), m.Minters)
	}
}

// TestTheAnthropicMinterMintsAtTheLocalStacksStandIns: the anthropic-federation minter
// newRequestMachine builds reads the bound account's Google identity token at the IAM that
// BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL names, for Anthropic's audience, and trades it at the
// exchange that BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL names. The local stack's check of the
// anthropic kind reads both stand-ins' records, so a minter that kept Google's and Anthropic's own
// endpoints would send the stack's mint to the internet and the check would read nothing.
//
//nolint:paralleltest // it sets environment variables of the whole process (ciphertokentest.NewMetadataStand, t.Setenv).
func TestTheAnthropicMinterMintsAtTheLocalStacksStandIns(t *testing.T) {
	const (
		account   = "robot-1@acme-deployment.iam.gserviceaccount.com"
		standIn   = "sk-ant-oat01-the-stand-ins-token"
		secret    = "ANTHROPIC_K"
		storedVal = `{"organization_id":"00000000-0000-4000-8000-000000000000","federation_rule_id":"fdrl_01examplerule","service_account_id":"svac_01exampletarget","service_account":"` + account + `"}`
	)
	ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	var exchanged []map[string]any
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		exchanged = append(exchanged, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": standIn, "expires_in": 3600, "token_type": "bearer"})
	}))
	t.Cleanup(exchange.Close)
	secretFile := signInClientSecretFile(t)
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
			"BROKER_POLICY_GATE_PERSONS":              bootGatePersons,
			"BROKER_SERVICE_ACCOUNT_SECRETS":          secret + "=" + account,
			"BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL": exchange.URL + "/v1/oauth/token",
			"BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL": iam.Server.URL,
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	minted, err := m.Minters[policy.TypeAnthropicFederation].Mint(t.Context(), secrets.MintRequest{
		Name: secret, Source: secret, Type: policy.TypeAnthropicFederation, HumanTier: true, Value: storedVal,
		BoundAccount: cfg.PolicyConfiguration.ServiceAccounts[secret],
	})
	if err != nil || minted.Value != standIn {
		t.Fatalf("the anthropic-federation minter answered a value of %d bytes, %v; want the stand-in exchange's token", len(minted.Value), err)
	}
	asked := iam.Requests()
	if len(asked) != 1 || !strings.Contains(asked[0].Path, "/serviceAccounts/"+account+":generateIdToken") || asked[0].Body["audience"] != secrets.AnthropicAudience {
		t.Fatalf("the stand-in IAM was asked %+v; want one generateIdToken of %s for %s", asked, account, secrets.AnthropicAudience)
	}
	if len(exchanged) != 1 || exchanged[0]["assertion"] != ciphertokentest.IAMIdentityToken || exchanged[0]["service_account_id"] != "svac_01exampletarget" {
		t.Fatalf("the stand-in exchange was sent %d bodies, the first %v; want one whose assertion is the stand-in IAM's identity token", len(exchanged), exchanged)
	}
}

func TestMainRefusesPortZeroPublicURLInProduction(t *testing.T) {
	t.Parallel()
	env := append(append(os.Environ(), productionEnv(t, nil)...),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
	)
	ran := runAtStart(t, "broker", buildBroker(t), env)
	out := ran.output()
	if ran.exit == 0 {
		t.Fatalf("broker BROKER_PUBLIC_URL=http://127.0.0.1:0 in production: want a nonzero exit, got exit=%d output=%s", ran.exit, out)
	}
	const wantSubstring = `port 0 is never dialable in production`
	if !strings.Contains(out, wantSubstring) {
		t.Fatalf("broker refused to boot (exit %d) but its output didn't name the reason: %s\nwant it to contain: %s",
			ran.exit, out, wantSubstring)
	}
	if strings.Contains(out, "broker listening") {
		t.Fatalf(`broker refused to boot but still logged "broker listening" first — the guard ran after binding: %s`, out)
	}
}

func TestMainRefusesAnHTTPEdgeURLInProduction(t *testing.T) {
	t.Parallel()
	env := append(append(os.Environ(), productionEnv(t, nil)...),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://broker.invalid",
		"BROKER_MACHINE_LOGIN_URL=https://dispatch.invalid/credentials/machine",
		"BROKER_EDGE_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_EDGE_URL=http://edge.invalid",
		"BROKER_EDGE_MACHINE_LOGIN_URL=https://dispatch.edge.invalid/credentials/machine",
	)
	ran := runAtStart(t, "broker", buildBroker(t), env)
	out := ran.output()
	if ran.exit == 0 {
		t.Fatalf("broker BROKER_EDGE_URL=http://edge.invalid in production: want a nonzero exit, got exit=%d output=%s", ran.exit, out)
	}
	const wantSubstring = `must be https in production`
	if !strings.Contains(out, wantSubstring) {
		t.Fatalf("broker refused to boot (exit %d) but its output didn't name the reason: %s\nwant it to contain: %s",
			ran.exit, out, wantSubstring)
	}
	if strings.Contains(out, "broker listening") || strings.Contains(out, "broker edge listening") {
		t.Fatalf(`broker refused to boot but still logged that it was listening first: %s`, out)
	}
}

const rdsTestHost = "example-cluster.cluster-abcdefghijkl.us-west-2.rds.amazonaws.com"

func noAWSEnv(t *testing.T) []string {
	t.Helper()
	empty := filepath.Join(t.TempDir(), "aws-config")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"AWS_REGION=", "AWS_DEFAULT_REGION=", "AWS_PROFILE=", "AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=",
		"AWS_SESSION_TOKEN=", "AWS_CONFIG_FILE=" + empty, "AWS_SHARED_CREDENTIALS_FILE=" + empty,
		"AWS_EC2_METADATA_DISABLED=true", "AWS_CONTAINER_CREDENTIALS_FULL_URI=", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=",
		"AWS_WEB_IDENTITY_TOKEN_FILE=",
	}
}

func buildBroker(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker"})
}

func buildBrokerWithTestTimeUnit(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "cipherd-test-time-unit",
		Flags: []string{"-tags", "cipher_test_time_unit"},
	})
}

func brokerGivingUp(t *testing.T) (binary, giveUp string) {
	t.Helper()
	return buildBrokerWithTestTimeUnit(t), giveUpLine(t)
}

func brokerGivingUpInCluster(t *testing.T) (binary, giveUp string) {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "cipherd-test-time-unit",
		Flags: []string{"-tags", "cipher_test_time_unit", "-ldflags", "-X github.com/sjawhar/envoy/internal/cipher/config.testGiveUpInCluster=on"},
	}), giveUpLine(t)
}

func giveUpLine(t *testing.T) string {
	return "BROKER_TEST_GIVE_UP=" + clock.DeadlineAt(testwait.GiveUpAt(t)).String()
}

func refusedBrokerEnv(t *testing.T, env []string) []string {
	t.Helper()
	noPassfile := writeTempFile(t, "pgpass", nil)
	return append(append(append(append(os.Environ(), productionEnv(t, env)...), noAWSEnv(t)...),
		"PGPASSWORD=", "PGPASSFILE="+noPassfile), env...)
}

func runRefusedBroker(t *testing.T, binPath string, env ...string) string {
	t.Helper()
	exit, out := startRefusedBroker(t, binPath, env)
	if exit == 0 {
		t.Fatalf("broker: want a nonzero exit, got exit=%d output=%s", exit, out)
	}
	if strings.Contains(out, "broker listening") {
		t.Fatalf(`broker refused to boot but logged "broker listening" first: %s`, out)
	}
	return out
}

func TestMainRefusesAnIAMURLThatDoesNotVerifyItsHost(t *testing.T) {
	t.Parallel()
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://agent_secrets_broker@"+rdsTestHost+":5432/agent_secrets?sslmode=require",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
	)
	for _, want := range []string{"BROKER_DATABASE_URL signs in to " + rdsTestHost + " by RDS IAM token", "its sslmode is not verify-full"} {
		if !strings.Contains(out, want) {
			t.Fatalf("broker refused, but its output does not say %q: %s", want, out)
		}
	}
}

func signsInBy(log, method string) bool {
	return len(recordsWith(log, "database sign-in", map[string]any{"severity": "INFO", "method": method})) != 0
}

// If this test fails because it is brittle, delete it.
func TestMainMintsTokensBeforeOpeningTheDatabase(t *testing.T) {
	t.Parallel()
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://agent_secrets_broker@"+rdsTestHost+":5432/agent_secrets?sslmode=verify-full&sslrootcert=../../docker/rds-global-bundle.pem",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
	)
	if !strings.Contains(out, "needs an AWS region") {
		t.Fatalf("broker refused, but not for the missing AWS region the token minter needs: %s", out)
	}
	if !signsInBy(out, "rds-iam") || signsInBy(out, "password") {
		t.Fatalf("broker output has no INFO %q line naming method rds-iam, or names the password method too:\n%s", "database sign-in", out)
	}
}

func TestMainSignsInToALocalPasswordlessURLAsGiven(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	password, _ := parsed.User.Password()
	parsed.User = url.User(parsed.User.Username())
	passfile := filepath.Join(t.TempDir(), "pgpass")
	if err := os.WriteFile(passfile, []byte("*:*:*:"+parsed.User.Username()+":"+password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append(noAWSEnv(t),
		"BROKER_DATABASE_URL="+parsed.String(),
		"PGPASSFILE="+passfile,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
	)})
	addr, boot := broker.Addr, broker.Boot
	requireHealthy(t, addr)
	if !signsInBy(boot, "password") || signsInBy(boot, "rds-iam") {
		t.Fatalf("boot log has no INFO %q line naming method password, or names the rds-iam method too:\n%s", "database sign-in", boot)
	}
}

// TestTheBrokerLogsTheSessionAccountPairsItRead drives the real binary twice. Started with
// BROKER_SESSION_ACCOUNT_PAIRS, it logs one "session account pairs" line at boot, at INFO and on,
// whose pairs are each pair as the setting wrote it, in the setting's order, joined by one space:
// the pairs config.Load read and not the raw value, which here carries the whitespace an
// operator's manifest may. The first pair's accounts and the two pairs are each written out of
// sorted order, so a line that sorted either does not match. Started without the setting, the
// line says off, names no pairs, and names the setting in what being off means.
func TestTheBrokerLogsTheSessionAccountPairsItRead(t *testing.T) {
	t.Parallel()
	const (
		workerPair   = "system:serviceaccount:example-ns:example-worker=system:serviceaccount:example-next:example-worker"
		reviewerPair = "system:serviceaccount:example-ns:example-reviewer=system:serviceaccount:example-next:example-reviewer"
	)
	binary := buildBroker(t)
	start := func(t *testing.T, env ...string) *brokerProcess {
		t.Helper()
		return startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		}, env...)})
	}
	line := func(t *testing.T, broker *brokerProcess) map[string]any {
		t.Helper()
		broker.AwaitRecord(t, "session account pairs", nil)
		lines := recordsWith(broker.Log(), "session account pairs", nil)
		if len(lines) != 1 {
			t.Fatalf("the broker logged %d %q lines, want one:\n%s", len(lines), "session account pairs", broker.Log())
		}
		return lines[0]
	}

	t.Run("with the setting", func(t *testing.T) {
		broker := start(t, "BROKER_SESSION_ACCOUNT_PAIRS=  "+workerPair+"\n\t"+reviewerPair+" ")
		want := map[string]any{"severity": "INFO", "state": "on", "pairs": workerPair + " " + reviewerPair}
		if got := line(t, broker); !carries(got, want) {
			t.Fatalf("the broker logged %v, want %v: each pair as written, in the order given", got, want)
		}
	})

	t.Run("without the setting", func(t *testing.T) {
		got := line(t, start(t))
		detail, _ := got["detail"].(string)
		_, pairs := got["pairs"]
		if !carries(got, map[string]any{"severity": "INFO", "state": "off"}) || pairs || !strings.Contains(detail, "BROKER_SESSION_ACCOUNT_PAIRS") {
			t.Fatalf("the broker logged %v, want state off at INFO with no pairs and a detail naming BROKER_SESSION_ACCOUNT_PAIRS", got)
		}
	})
}

func TestTheBrokerRefusesABadSessionAccountPair(t *testing.T) {
	t.Parallel()
	const (
		good = "system:serviceaccount:example-ns:example-worker=system:serviceaccount:example-next:example-worker"
		bad  = "system:serviceaccount:example-ns:example-reviewer=system:serviceaccount:example-ns:example-reviewer"
	)
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_SESSION_ACCOUNT_PAIRS="+good+" "+bad,
	)
	refusals := recordsWith(out, "broker: fatal", nil)
	if len(refusals) != 1 {
		t.Fatalf("the broker logged %d %q lines, want one:\n%s", len(refusals), "broker: fatal", out)
	}
	refusal, _ := refusals[0]["error"].(string)
	if !strings.Contains(refusal, "BROKER_SESSION_ACCOUNT_PAIRS") || !strings.Contains(refusal, strconv.Quote(bad)) || strings.Contains(refusal, strconv.Quote(good)) {
		t.Fatalf("the broker refused with %q, want a refusal naming BROKER_SESSION_ACCOUNT_PAIRS and the entry %q, and not the good pair %q", refusal, bad, good)
	}
}

const stopGrace = 90 * time.Second

func stopWait(t *testing.T) time.Duration {
	deadline, bounded := t.Deadline()
	if !bounded {
		return stopGrace
	}
	return min(stopGrace, time.Until(deadline)-testwait.CleanupShare())
}

type brokerOptions struct {
	Env                []string
	Binary             string
	NoWaitForListening bool
}

type brokerProcess struct {
	*cmdtest.Process
	Addr        string
	Boot        string
	metricsAddr string
}

const metricsListenEnv = "BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0"

const drainEnv = "BROKER_DRAIN_SECONDS=0"

func brokerEnv(t *testing.T, env []string) []string {
	t.Helper()
	return append(append(append(os.Environ(), productionEnv(t, env)...), metricsListenEnv, drainEnv), env...)
}

// settingsOf reads env as a process does: the last value of a name is the one it has.
func settingsOf(env []string) map[string]string {
	settings := map[string]string{}
	for _, setting := range env {
		name, value, _ := strings.Cut(setting, "=")
		settings[name] = value
	}
	return settings
}

// rollout is a deployment's change to another policy, as the files its apply mounts. Env mounts
// them in a broker that goes on serving its own policy: the candidate's profiles file and policy
// settings, and the activation request, which is absent until publish writes it. converts is whether
// the change converts the policy store of the database at database.
type rollout struct {
	Env      []string
	request  policyrev.ActivationRequest
	file     string
	database string
	converts bool
}

// newRollout is the rollout to the policy a broker started with env serves, at the address of each
// of publicURLs, or at env's own for none. The request's identity is computed from the inputs, as
// an apply computes it, and not read from a process: the configuration's digest is of the descriptor
// version that policy has over the head of env's database.
func newRollout(t *testing.T, env []string, publicURLs ...string) *rollout {
	t.Helper()
	settings := settingsOf(brokerEnv(t, env))
	if len(publicURLs) == 0 {
		publicURLs = []string{settings["BROKER_PUBLIC_URL"]}
	}
	addresses := make([]string, len(publicURLs))
	for i, publicURL := range publicURLs {
		var err error
		if addresses[i], err = servingAddress(publicURL); err != nil {
			t.Fatal(err)
		}
	}
	inputs, err := config.LoadPolicyInputs(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatalf("read the candidate's policy settings: %v", err)
	}
	data, err := os.ReadFile(settings["BROKER_PROFILES_FILE"])
	if err != nil {
		t.Fatalf("read the candidate's profiles file: %v", err)
	}
	profiles, err := policy.ParseProfiles(data)
	if err != nil {
		t.Fatalf("parse the candidate's profiles file: %v", err)
	}
	database := settings["BROKER_DATABASE_URL"]
	head := headUnder(t, database)
	version := policy.DescriptorVersionOver(head, profiles.Generation(), profiles.ConvertsPolicy())
	_, configuration, err := inputs.Configuration.DescriptorOf(version)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for _, name := range config.PolicySettings() {
		listed[name] = settings[name]
	}
	candidateSettings, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	r := &rollout{
		request:  policytest.ActivationRequest(policyrev.Candidate{ProfileGeneration: profiles.Generation(), ProfileFileDigest: profiles.FileDigest(), ConfigurationDigest: configuration}, addresses...),
		file:     filepath.Join(t.TempDir(), "activation-request.json"),
		database: database,
		// Only a converted head is of the version a conversion writes, so a file that opts in converts
		// over every other head.
		converts: profiles.ConvertsPolicy() && head.DescriptorVersion != version,
	}
	r.Env = []string{
		"BROKER_CANDIDATE_PROFILES_FILE=" + settings["BROKER_PROFILES_FILE"],
		"BROKER_CANDIDATE_POLICY_SETTINGS_FILE=" + writeTempFile(t, "candidate-policy-settings.json", candidateSettings),
		"BROKER_POLICY_ACTIVATION_FILE=" + r.file,
	}
	return r
}

// headUnder is the identity of the policy head of the database at databaseURL, and of none before a
// broker has migrated it.
func headUnder(t *testing.T, databaseURL string) policyrev.Head {
	t.Helper()
	ctx, db := testwait.Context(t), connectToBroker(t, databaseURL)
	var migrated bool
	if err := db.QueryRow(ctx, `select to_regclass('policy_head') is not null`).Scan(&migrated); err != nil {
		t.Fatalf("look for the policy head: %v", err)
	}
	if !migrated {
		return policyrev.Head{}
	}
	head, err := store.ReadPolicyIdentity(ctx, db)
	if err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	return head
}

// publish writes the activation request where every broker of the rollout reads it at each beat. That
// of a rollout that converts names the head as it is now, as a check that ran just before would.
func (r *rollout) publish(t *testing.T) {
	t.Helper()
	if r.converts {
		r.request.CheckedHead = headUnder(t, r.database).Checked()
	}
	r.write(t, r.request)
}

// write puts request, as it stands, where every broker of the rollout reads it.
func (r *rollout) write(t *testing.T, request policyrev.ActivationRequest) {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	writeWhole(t, r.file, string(data))
}

// raiseGeneration takes the database of a deployment whose brokers, all started with from, have
// stopped to the policy of a broker started with to, which then starts at the head. It does so as a
// deployment does: one broker serves from's policy, holds to's as its candidate, commits the
// published activation request and stops. That broker has every runtime setting that either policy
// uses, to's value where both set one, and extra over them, for a setting whose one value must
// serve both. It answers that broker's log.
func raiseGeneration(t *testing.T, binary string, from, to []string, extra ...string) string {
	t.Helper()
	next := newRollout(t, to)
	was, is := settingsOf(brokerEnv(t, from)), settingsOf(brokerEnv(t, to))
	ofPolicy := append(config.PolicySettings(), "BROKER_PROFILES_FILE")
	names := maps.Clone(was)
	maps.Copy(names, is)
	var env []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		value := is[name]
		if value == "" || slices.Contains(ofPolicy, name) {
			value = was[name]
		}
		env = append(env, name+"="+value)
	}
	broker := startBroker(t, brokerOptions{Binary: binary, Env: slices.Concat(env, next.Env, extra)})
	// Its first load can commit a revision, so the request is made over the head it serves.
	next.publish(t)
	broker.AwaitRecord(t, policyActivationCommittedMessage, map[string]any{"request_id": next.request.ID})
	broker.stop(t)
	return broker.Log()
}

// stop ends p as its deployment does, which takes its row off the inventory of an activation.
func (p *brokerProcess) stop(t *testing.T) {
	t.Helper()
	p.Terminate(t)
	if err := p.AwaitExit(t); err != nil {
		t.Fatalf("the broker at %s exited %v after its SIGTERM; want 0:\n%s", p.Addr, err, p.Log())
	}
}

func startBroker(t *testing.T, options brokerOptions) *brokerProcess {
	t.Helper()
	binary := options.Binary
	if binary == "" {
		binary = buildBroker(t)
	}
	cmd := exec.Command(binary)
	cmd.Env = brokerEnv(t, options.Env)
	p := &brokerProcess{Process: cmdtest.Start(t, "broker", cmd)}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.Exited:
		case <-time.After(stopWait(t)):
		}
	})
	if !options.NoWaitForListening {
		p.AwaitListening(t)
	}
	return p
}

func (p *brokerProcess) Log() string {
	return p.Output.String()
}

func (p *brokerProcess) Await(t *testing.T, want string) string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the broker to log a whole line carrying %q", want), func() (string, bool) {
		text := p.Log()
		text = text[:strings.LastIndexByte(text, '\n')+1]
		return text, strings.Contains(text, want)
	})
}

func (p *brokerProcess) AwaitRecord(t *testing.T, message string, fields map[string]any) map[string]any {
	t.Helper()
	var found []map[string]any
	testwait.Until(t, fmt.Sprintf("the broker to log a %q line carrying %v", message, fields), func() (string, bool) {
		log := p.Log()
		found = recordsWith(log, message, fields)
		return log, len(found) != 0
	})
	return found[0]
}

func awaitLogCaughtUp(t *testing.T, broker *brokerProcess) {
	t.Helper()
	pods := podBroker{t: t, base: "http://" + broker.Addr}
	status, body := pods.post("/v1/requests", nil, map[string]any{})
	var refused struct {
		AnswerID string `json:"answer_id"`
	}
	pods.decode(body, &refused)
	if status != http.StatusUnauthorized || refused.AnswerID == "" {
		t.Fatalf("a request with no proof to %s = %d %s, want 401 naming its answer_id", pods.base, status, strings.TrimSpace(string(body)))
	}
	broker.AwaitRecord(t, answer.RefusalMessage, map[string]any{"answer_id": refused.AnswerID})
}

func (p *brokerProcess) MetricsAddr(t *testing.T) string {
	t.Helper()
	if p.metricsAddr == "" {
		addr, _ := p.AwaitRecord(t, "broker metrics listening", nil)["addr"].(string)
		if addr == "" {
			t.Fatalf("the broker's %q line names no addr:\n%s", "broker metrics listening", p.Log())
		}
		p.metricsAddr = addr
	}
	return p.metricsAddr
}

func scrapeMetric(t *testing.T, addr, metric string) map[string]float64 {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := brokerHTTP.Do(req)
	if err != nil {
		t.Fatalf("GET http://%s/metrics: %v", addr, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET http://%s/metrics = %d, %v; want 200:\n%s", addr, resp.StatusCode, err, body)
	}
	return metricSamples(t, addr, string(body), metric)
}

// metricSamples is each sample of metric in scrape, the body of a GET /metrics at addr, by the
// label text between its braces, as scrapeMetric answers them, so one scrape serves every series
// a caller reads from it.
func metricSamples(t *testing.T, addr, scrape, metric string) map[string]float64 {
	t.Helper()
	samples := map[string]float64{}
	for line := range strings.Lines(scrape) {
		line = strings.TrimSuffix(line, "\n")
		cut := strings.LastIndexByte(line, ' ')
		if strings.HasPrefix(line, "#") || cut < 0 {
			continue
		}
		series, labels := line[:cut], ""
		if series != metric {
			inner, ok := strings.CutPrefix(series, metric+"{")
			if !ok || !strings.HasSuffix(inner, "}") {
				continue
			}
			labels = strings.TrimSuffix(inner, "}")
		}
		value, err := strconv.ParseFloat(line[cut+1:], 64)
		if err != nil {
			t.Fatalf("the scrape at %s holds a %s sample whose value is no number: %q", addr, metric, line)
		}
		samples[labels] = value
	}
	return samples
}

func (p *brokerProcess) awaitListeningLine(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the broker's listening line", func() (string, bool) {
		if addr, boot, ok := listeningIn(p.Log()); ok {
			p.Addr, p.Boot = addr, boot
			return boot, true
		}
		select {
		case <-p.Exited:
			if addr, boot, ok := listeningIn(p.Log()); ok {
				p.Addr, p.Boot = addr, boot
				return boot, true
			}
			t.Fatalf("the broker exited without ever logging %q:\n%s", "broker listening", p.Log())
		default:
		}
		return p.Log(), false
	})
}

func (p *brokerProcess) AwaitListening(t *testing.T) {
	t.Helper()
	p.awaitListeningLine(t)
	testwait.Until(t, "the broker to publish a policy head", func() (string, bool) {
		select {
		case <-p.Exited:
			return p.Log(), true
		default:
		}
		log := p.Log()
		return log, len(recordsWith(log, policy.PolicyRevisionMessage, nil)) != 0
	})
}

func listeningIn(log string) (addr, boot string, ok bool) {
	end := 0
	for line := range strings.Lines(log) {
		end += len(line)
		if record, isRecord := logRecord(line); isRecord && record["message"] == "broker listening" {
			if addr, _ := record["addr"].(string); addr != "" {
				return addr, log[:end], true
			}
		}
	}
	return "", "", false
}

func logRecord(line string) (map[string]any, bool) {
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil || record == nil {
		return nil, false
	}
	return record, true
}

func recordsWith(log, message string, fields map[string]any) []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(log) {
		if record, ok := logRecord(line); ok && record["message"] == message && carries(record, fields) {
			found = append(found, record)
		}
	}
	return found
}

// carries reports whether record holds every field of fields, each compared as the JSON value the
// line holds it as: an int a test names is the number JSON reads as a float64.
func carries(record, fields map[string]any) bool {
	for key, want := range fields {
		if number, isInt := want.(int); isInt {
			want = float64(number)
		}
		if got, ok := record[key]; !ok || !reflect.DeepEqual(got, want) {
			return false
		}
	}
	return true
}

type rereadRateLine struct {
	Replicas int
	Every    time.Duration
	Burst    int
}

func rereadRateIn(log string) (rate rereadRateLine, ok bool) {
	for _, record := range recordsWith(log, "broker reread rate", nil) {
		replicas, replicasOK := record["replicas"].(float64)
		text, _ := record["every"].(string)
		every, everyErr := time.ParseDuration(text)
		burst, burstOK := record["burst"].(float64)
		if !replicasOK || everyErr != nil || !burstOK {
			continue
		}
		rate, ok = rereadRateLine{Replicas: int(replicas), Every: every, Burst: int(burst)}, true
	}
	return rate, ok
}

func (p *brokerProcess) AwaitExit(t *testing.T) error {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the broker at %s to exit after it was asked to stop", p.Addr), func() (string, bool) {
		select {
		case <-p.Exited:
			return "", true
		default:
			return p.Log(), false
		}
	})
	if p.Cmd.ProcessState.Success() {
		return nil
	}
	return &exec.ExitError{ProcessState: p.Cmd.ProcessState}
}

func requireHealthy(t *testing.T, addr string) {
	t.Helper()
	if status, body := healthz(t, addr); status != http.StatusOK {
		t.Fatalf("GET http://%s/healthz: status %d %s, want 200", addr, status, body)
	}
}

func refusedSecretEnv(t *testing.T, databaseURL string) []string {
	t.Helper()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	const memorySecrets = `{"secrets": [
		{"name": "example/agent-secrets/demo-key", "tags": {"owner": "shared", "tier": "agent"}, "value": "demo"},
		{"name": "example/agent-secrets/untagged-key", "tags": {"owner": "sjawhar", "tier": "agent"}, "value": "nope"},
		{"name": "example/agent-secrets/service-key", "tags": {"owner": "example-service", "tier": "agent"}, "value": "service"}
	]}`
	if err := os.WriteFile(memorySecretsFile, []byte(memorySecrets), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_SERVICES=example-service=system:serviceaccount:example:example-sa",
	}
}

func TestMainLogsRealBoundAddress(t *testing.T) {
	t.Parallel()
	broker := startBroker(t, brokerOptions{Env: refusedSecretEnv(t, storetest.URL(t))})
	addr, boot := broker.Addr, broker.Boot
	refused := map[string]any{"severity": "ERROR", "name": "example/agent-secrets/untagged-key", "reason": "owner-tag-malformed", "owner": "", "first_load": true}
	if lines := recordsWith(boot, policy.RefusedMessage, map[string]any{"name": "example/agent-secrets/untagged-key"}); len(lines) != 1 || !carries(lines[0], refused) {
		t.Fatalf("boot log holds %v as its %q lines for untagged-key; want one, carrying %v:\n%s", lines, policy.RefusedMessage, refused, boot)
	}
	if served := recordsWith(boot, policy.RefusedMessage, map[string]any{"name": "example/agent-secrets/service-key"}); len(served) != 0 {
		t.Fatalf("boot log refuses the secret example-service owns, which BROKER_SERVICES registers: %v", served)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("logged address %q did not parse as host:port: %v", addr, err)
	}
	if host != "127.0.0.1" {
		t.Fatalf("logged address %q: want host 127.0.0.1, got %q", addr, host)
	}
	if port == "" || port == "0" {
		t.Fatalf("logged address %q: want a real, nonzero port, got %q", addr, port)
	}

	requireHealthy(t, addr)
}

func TestTheBinaryLogsOneJSONObjectPerLine(t *testing.T) {
	t.Parallel()
	broker := startBroker(t, brokerOptions{NoWaitForListening: true, Env: refusedSecretEnv(t, storetest.URL(t))})
	line := func(log, message, severity string, fields map[string]any) map[string]any {
		t.Helper()
		var text string
		for candidate := range strings.Lines(log) {
			if strings.Contains(candidate, message) {
				text = candidate
				break
			}
		}
		if text == "" {
			t.Fatalf("the broker logged no line carrying %q:\n%s", message, log)
		}
		record, ok := logRecord(text)
		if !ok {
			t.Fatalf("the broker's %q line is not one JSON object:\n%s", message, text)
		}
		stamp, _ := record["time"].(string)
		if at, err := time.Parse(time.RFC3339Nano, stamp); err != nil || at.Location() != time.UTC {
			t.Errorf("the %q line's time is %q (%v); want RFC 3339 in UTC: %s", message, stamp, err, text)
		}
		if record["message"] != message || record["severity"] != severity || !carries(record, fields) {
			t.Errorf("the %q line reads message %v, severity %v; want message %q, severity %s and the fields %v: %s",
				message, record["message"], record["severity"], message, severity, fields, text)
		}
		return record
	}

	log := broker.Await(t, "broker listening")
	addr, _ := line(log, "broker listening", "INFO", nil)["addr"].(string)
	if addr == "" {
		t.Fatalf("the %q line carries no addr field:\n%s", "broker listening", log)
	}
	line(log, policy.RefusedMessage, "ERROR", map[string]any{"name": "example/agent-secrets/untagged-key", "reason": "owner-tag-malformed", "owner": "", "first_load": true})

	status, header, _ := post(t, "http://"+addr+"/v1/secrets/bad%20name/reread")
	if status != http.StatusBadRequest {
		t.Fatalf("POST /v1/secrets/bad%%20name/reread = %d; want 400", status)
	}
	line(broker.Await(t, answer.RefusalMessage), answer.RefusalMessage, "WARNING", map[string]any{
		"answer_id": header.Get(answer.Header), "code": "SECRET_NAME_INVALID", "secrets": []any{"bad name"}, "caller_class": answer.CallerPublic,
	})
}

func TestTheBrokerServesItsMetricsOnAPortOfItsOwn(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	broker := startBroker(t, brokerOptions{Env: refusedSecretEnv(t, databaseURL)})
	metricsAddr := broker.MetricsAddr(t)
	host, port, err := net.SplitHostPort(metricsAddr)
	if err != nil || host != "127.0.0.1" || port == "0" || metricsAddr == broker.Addr {
		t.Fatalf("the broker logged its metrics port as %q (%v); want a port of its own on 127.0.0.1, apart from the API's %s", metricsAddr, err, broker.Addr)
	}

	reads := scrapeMetric(t, metricsAddr, "broker_policy_store_reads_total")
	if reads[`read="list"`] < 1 {
		t.Fatalf("after its boot the broker counts %v store reads; want its boot's whole-namespace loads as read=\"list\"", reads)
	}
	if status, _, answer := broker.sessionReread(t, databaseURL, "SERVICE_KEY"); status != http.StatusOK || answer["served"] != true {
		t.Fatalf("a session's reread of SERVICE_KEY = status %d, %v; want served, its owner a service BROKER_SERVICES registers", status, answer)
	}
	after := scrapeMetric(t, metricsAddr, "broker_policy_store_reads_total")
	if after[`read="describe"`] != reads[`read="describe"`]+1 || after[`read="list"`] != reads[`read="list"`] {
		t.Fatalf("one reread moved the store reads from %v to %v; want one more read=\"describe\" and no more read=\"list\"", reads, after)
	}
	unservable := scrapeMetric(t, metricsAddr, "broker_unservable_secrets")
	if want := map[string]float64{`secret="example/agent-secrets/untagged-key",reason="owner-tag-malformed",owner=""`: 1}; !maps.Equal(unservable, want) {
		t.Fatalf("broker_unservable_secrets reads %v; want the one refused secret alone, %v", unservable, want)
	}

	for _, row := range []struct {
		name, method, url string
		status            int
	}{
		{"the scrape", http.MethodGet, "http://" + metricsAddr + "/metrics", http.StatusOK},
		{"the liveness of a broker with no auth service", http.MethodGet, "http://" + metricsAddr + "/livez", http.StatusOK},
		{"another path on the metrics port", http.MethodGet, "http://" + metricsAddr + "/healthz", http.StatusNotFound},
		{"another method on the metrics port", http.MethodPost, "http://" + metricsAddr + "/metrics", http.StatusMethodNotAllowed},
		{"the scrape on the API's port", http.MethodGet, "http://" + broker.Addr + "/metrics", http.StatusNotFound},
		{"the liveness on the API's port", http.MethodGet, "http://" + broker.Addr + "/livez", http.StatusNotFound},
	} {
		req, err := http.NewRequestWithContext(testwait.Context(t), row.method, row.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := brokerHTTP.Do(req)
		if err != nil {
			t.Fatalf("%s: %s %s: %v", row.name, row.method, row.url, err)
		}
		resp.Body.Close()
		if resp.StatusCode != row.status {
			t.Errorf("%s: %s %s = %d; want %d", row.name, row.method, row.url, resp.StatusCode, row.status)
		}
		if row.status == http.StatusOK && strings.HasSuffix(row.url, "/metrics") && !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
			t.Errorf("%s: Content-Type %q; want the Prometheus text format's text/plain; version=0.0.4", row.name, resp.Header.Get("Content-Type"))
		}
	}
}

func TestTheBrokerRefusesUppercaseNamesWhenTheSwitchIsOff(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	const memorySecrets = `{"secrets": [
		{"name": "example/agent-secrets/typesafe-api-key", "tags": {"owner": "shared", "tier": "agent"}, "value": "uppercase"},
		{"name": "example/agent-secrets/typesafe_acme", "tags": {"owner": "acme@example.com", "tier": "agent"}, "value": "dotted"}
	]}`
	broker := startBroker(t, brokerOptions{Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + writeTempFile(t, "memory-secrets.json", []byte(memorySecrets)),
		"BROKER_PROFILES_FILE=" + profilesFile(t, `{"profiles": []}`),
		"BROKER_UPPERCASE_NAMES=off",
	}})
	unservable := scrapeMetric(t, broker.MetricsAddr(t), "broker_unservable_secrets")
	if want := map[string]float64{`secret="example/agent-secrets/typesafe-api-key",reason="name-malformed",owner="shared"`: 1}; !maps.Equal(unservable, want) {
		t.Fatalf("broker_unservable_secrets reads %v; want the uppercase secret alone, %v", unservable, want)
	}
	if status, _, answer := broker.sessionReread(t, databaseURL, "TYPESAFE_API_KEY"); status != http.StatusOK || answer["served"] != false || answer["reason"] != policy.ReasonNameMalformed {
		t.Errorf("a session's reread of TYPESAFE_API_KEY = status %d, %v; want it refused %s, as the load refuses it", status, answer, policy.ReasonNameMalformed)
	}
	if status, _, answer := broker.sessionReread(t, databaseURL, "typesafe.acme"); status != http.StatusOK || answer["served"] != true {
		t.Errorf("a session's reread of typesafe.acme = status %d, %v; want it served", status, answer)
	}
}

func profilesFile(t *testing.T, profiles string) string {
	t.Helper()
	return writeTempFile(t, "profiles.json", []byte(profiles))
}

func emptyProfilesAt(t *testing.T, generation int64) string {
	t.Helper()
	return "BROKER_PROFILES_FILE=" + profilesFile(t, atGeneration(t, `{"profiles": []}`, generation))
}

func airlockCAFiles(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "broker airlock test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "airlock-ca.crt")
	keyFile = filepath.Join(dir, "airlock-ca.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func writeTempFile(t *testing.T, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func airlockEnv(t *testing.T) []string {
	t.Helper()
	certFile, keyFile := airlockCAFiles(t)
	return []string{
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
	}
}

func TestMainRefusesAProfilesFileItCannotServe(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	missing := filepath.Join(t.TempDir(), "absent.json")
	refused := func(t *testing.T, path string, want, absent []string) {
		t.Helper()
		out := runRefusedBroker(t, binary, append(airlockEnv(t),
			"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
			"BROKER_PUBLIC_URL=https://secrets.internal.example",
			"BROKER_PROFILES_FILE="+path,
		)...)
		if !strings.Contains(out, "BROKER_PROFILES_FILE") {
			t.Fatalf("broker refused, but its output does not name BROKER_PROFILES_FILE: %s", out)
		}
		text := strings.ReplaceAll(out, path, "")
		for _, want := range want {
			in := text
			if want == path {
				in = out
			}
			if !strings.Contains(in, want) {
				t.Fatalf("broker refused, but its output does not say %q: %s", want, out)
			}
		}
		for _, absent := range absent {
			if absent != "" && strings.Contains(text, absent) {
				t.Fatalf("broker refused, but its output repeats %q as the file writes it: %s", absent, out)
			}
		}
	}
	for name, c := range map[string]struct {
		path string
		want []string
	}{
		"a proxy block of a kind the kinds replaced, in a file of kinds": {
			path: profilesFile(t, `{"kinds": [{"name": "deel", "hosts": ["api.deel.com"], "ways": ["swap"]}], "profiles": [{"name": "DEEL_API_KEY", "proxy": {"hosts": ["api.deel.com"], "kind": "gcp"}}]}`),
			want: []string{"profiles[0]", "DEEL_API_KEY", "proxy is a proxy block, and a proxy block is no longer read", "declare the kind under kinds", "tag the source, DEEL_API_KEY, proxy="},
		},
		"a proxy block of a kind no block took, in a file of no kinds": {
			path: profilesFile(t, `{"profiles": [{"name": "DEEL_API_KEY", "proxy": {"hosts": ["api.deel.com"], "kind": "gcp"}}]}`),
			want: []string{"profiles[0]", "DEEL_API_KEY", "proxy.kind is", "gcp", "a proxy block's kind is"},
		},
		"a dpop block that sets a judge": {
			path: profilesFile(t, `{"profiles": [{"name": "RESULTS_TOKEN", "proxy": {"hosts": ["dispatch.test"], "headers": ["Authorization"],
				"allow": [{"method": "POST", "pathPrefix": "/api/v1/"}], "kind": "dpop", "judge": 1800}}]}`),
			want: []string{"profiles[0]", "RESULTS_TOKEN", "proxy.judge", "a profile of kind dpop has no judge"},
		},
		"a kind with no host": {
			path: profilesFile(t, `{"kinds": [{"name": "deel", "headers": ["x-api-key"], "ways": ["swap"]}], "profiles": []}`),
			want: []string{`kinds[0] \"deel\": names no host`},
		},
		"a profile name in lower case": {
			path: profilesFile(t, `{"profiles": [{"name": "deel_api_key"}]}`),
			want: []string{"profiles[0]", "deel_api_key", "not an agent secret name", "no caller can ask for it"},
		},
		"a profile name written with hyphens": {
			path: profilesFile(t, `{"profiles": [{"name": "DEEL-API-KEY"}]}`),
			want: []string{"profiles[0]", "DEEL-API-KEY", "not an agent secret name", "no caller can ask for it"},
		},
		"a requester service the deployment does not register": {
			path: profilesFile(t, `{"profiles": [{"name": "DEEL_API_KEY", "requesters": ["unregistered-service"]}]}`),
			want: []string{"profiles[0]", "DEEL_API_KEY", "requesters", "unregistered-service", "no registered service"},
		},
		"today's airlock rules file": {
			path: profilesFile(t, `{"secrets": [{"name": "DEEL_API_KEY", "hosts": ["api.deel.com"]}]}`),
			want: []string{"unknown field", "secrets"},
		},
		"a file that is not JSON": {
			path: profilesFile(t, "these are not the profiles you are looking for\n"),
			want: []string{"not JSON", "byte offset 2, line 1, column 2"},
		},
		"a path that cannot be read": {
			path: missing,
			want: []string{missing, "no such file"},
		},
	} {
		t.Run(name, func(t *testing.T) { refused(t, c.path, c.want, nil) })
	}
	for _, c := range ruleHostRows {
		t.Run("a host: "+c.name, func(t *testing.T) {
			path := profilesFile(t, profilesWithHosts(t, "DEEL_API_KEY", "api.deel.com", c.host))
			refused(t, path, append([]string{`kinds[0] \"` + hostsKind + `\": hosts[1]`}, c.want...), []string{c.absent})
		})
	}
	t.Run("a host made of a placeholder in upper case, which the broker's log masks", func(t *testing.T) {
		placeholder := strings.ToUpper(placeholder.Prefix + "zzyyxxwwvvuuttssrrqqppoonnmmllkk")
		path := profilesFile(t, profilesWithHosts(t, "DEEL_API_KEY", "api.deel.com", placeholder+".EXAMPLE."))
		refused(t, path, []string{`"severity":"ERROR"`, `"message":"broker: fatal"`, "write it as [placeholder].example"},
			[]string{placeholder, strings.ToLower(placeholder)})
	})
}

func TestMainStartsWithAProfilesFile(t *testing.T) {
	t.Parallel()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append(airlockEnv(t),
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_PROFILES_FILE="+profilesFile(t, `{"kinds": [
			{"name": "deel", "hosts": ["api.deel.com"], "ways": ["swap"], "allow": [{"method": "GET", "pathPrefix": "/rest/"}]}
		], "profiles": [
			{"name": "DEEL_READ", "source": "DEEL_API_KEY", "allow": [{"method": "GET", "pathPrefix": "/rest/v1/"}]}
		]}`),
	)})
	requireHealthy(t, broker.Addr)
}

func TestMainStartsWithAFileOfProxyBlocks(t *testing.T) {
	t.Parallel()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	profiles, err := filepath.Abs(proxyBlocksFixture)
	if err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append(airlockEnv(t),
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_SERVICES=legion-daemon=system:serviceaccount:legion:legion-daemon",
		"BROKER_PROFILES_FILE="+profiles,
	)})
	requireHealthy(t, broker.Addr)
}

func TestMainStartsWithAProxyHostWrittenAsTheProxyReadsIt(t *testing.T) {
	t.Parallel()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append(airlockEnv(t),
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_PROFILES_FILE="+profilesFile(t, profilesWithHosts(t, "DEEL_API_KEY", foldedRuleHosts...)),
	)})
	requireHealthy(t, broker.Addr)
}

func TestMainRefusesAnAirlockCertificateItCannotRead(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	missing := filepath.Join(t.TempDir(), "absent.crt")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	_, keyFile := airlockCAFiles(t)
	for name, c := range map[string]struct {
		path string
		want string
	}{
		"a path that cannot be read": {path: missing, want: "no such file"},
		"a file that is not PEM":     {path: writeTempFile(t, "plain.crt", []byte("not a certificate\n")), want: "PEM data in certificate input"},
		"a PEM block that is a key":  {path: writeTempFile(t, "key.crt", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})), want: "did find a private key"},
	} {
		t.Run(name, func(t *testing.T) {
			out := runRefusedBroker(t, binary,
				"BROKER_DATABASE_URL="+storetest.URL(t),
				"BROKER_PUBLIC_URL=https://secrets.internal.example",
				"BROKER_PROFILES_FILE="+profilesFile(t, deelKindFile),
				"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
				"BROKER_AIRLOCK_CA_CERT_FILE="+c.path,
				"BROKER_AIRLOCK_CA_KEY_FILE="+keyFile,
			)
			if !strings.Contains(out, "BROKER_AIRLOCK_CA_CERT_FILE") || !strings.Contains(out, c.want) {
				t.Fatalf("broker refused, but its output does not name BROKER_AIRLOCK_CA_CERT_FILE and %q: %s", c.want, out)
			}
		})
	}
}

func TestTheReleasesCertificateIsTheAuthoritysOwnAndCarriesNoKey(t *testing.T) {
	t.Parallel()
	certFile, keyFile := airlockCAFiles(t)
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	combined := writeTempFile(t, "combined.pem", append(append([]byte{}, certPEM...), keyPEM...))

	ca, err := proxy.NewAuthority(combined, keyFile, proxy.AuthorityOptions{})
	if err != nil {
		t.Fatalf("the authority on a file holding the certificate and the key: %v; the row is about a file the boot accepts", err)
	}
	released := ca.ReleaseRoots()
	if strings.Contains(released, "PRIVATE KEY") {
		t.Fatalf("the release carries a private key:\n%s", released)
	}
	block, rest := pem.Decode([]byte(released))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("the release carries %q and %d bytes after it; want one PEM certificate and nothing else", released, len(rest))
	}
	if !bytes.Equal(block.Bytes, ca.Certificate().Raw) {
		t.Fatal("the release's certificate is not the one the proxy signs with")
	}
	if released := (*proxy.Authority)(nil).ReleaseRoots(); released != "" {
		t.Fatalf("a broker with no airlock released %q; want nothing", released)
	}
}

// The boot's Cedar policy wiring. The refusals run the real binary, since a refusal is what the
// process does and not what a function returns; the source the boot builds is read from the one
// function main builds it with (policyLoader), never from a copy made beside it.

// seedUnconverted commits, over the empty database env names, the revision a broker that reads no
// policy store commits for that deployment, which is the state a deployment is in before any
// conversion: a head of its own profile generation, no row and no conversion recorded. The inputs
// are the ones a broker of env reads, so that broker finds its own policy at the head. env's
// profiles file holds no policy_store: a broker that reads no policy store refuses one that does.
func seedUnconverted(t *testing.T, env []string) {
	t.Helper()
	ctx := testwait.Context(t)
	settings := map[string]string{}
	for _, entry := range append(productionEnv(t, env), env...) {
		key, value, _ := strings.Cut(entry, "=")
		settings[key] = value
	}
	getenv := func(key string) string { return settings[key] }
	cfg, err := config.Load(getenv)
	if err != nil {
		t.Fatalf("load this deployment's settings: %v", err)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		t.Fatalf("open the broker's database: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the broker's database: %v", err)
	}
	backend, err := backends.Lookup(cfg.Secrets.Store())
	if err != nil {
		t.Fatal(err)
	}
	opened, err := backend.OpenStore(ctx, cfg.Secrets, secretstore.OpenEnv{Log: slog.Default(), Database: st.SecretStoreDatabase(), Now: time.Now})
	if err != nil {
		t.Fatalf("open the secret store: %v", err)
	}
	if opened.Close != nil {
		t.Cleanup(func() { _ = opened.Close() })
	}
	profiles, err := readProfiles(cfg.ProfilesFile, serviceNames(cfg))
	if err != nil {
		t.Fatalf("read the profiles file: %v", err)
	}
	registry := metrics.New()
	loader := policyLoader(cfg, st, opened.Store, profiles, registry,
		newGroupReader(cfg, "", &secrets.OwnGoogleCredential{}),
		newGitHubApp(cfg, secrets.NewRetry(registry), newKMS()), nil, getenv)
	loader.Policies, loader.Converted = nil, nil
	if _, err := policy.NewCurrent(ctx, loader, time.Hour); err != nil {
		t.Fatalf("commit the revision of a broker that reads no policy store: %v", err)
	}
}

// TestBootRefusesWithoutGatePersons takes one deployment, that stores an App and has not converted,
// through each raise of its profiles generation on the real binary, and reads the store after each.
//
//   - A raise without policy_store is routine: with neither BROKER_POLICY_GATE_PERSONS nor
//     BROKER_POLICY_GATE_OWNERS set, it commits one revision at the version before the policy
//     store, converts nothing, and the broker starts on it.
//   - A raise with policy_store is refused, by name, without those settings, and with a list that
//     leaves out the stored App or names one the store does not hold. Each leaves the store as it
//     was, and what served it can start again.
//   - A persons source of neither form refuses the start, whatever the file says.
//   - The same opt-in with its inputs and the right list converts, once: the control that shows the
//     refusals above were theirs. A broker that then starts on it converts nothing more.
//   - A later raise without policy_store, and without the two settings, stays converted.
func TestBootRefusesWithoutGatePersons(t *testing.T) {
	t.Parallel()
	const persons, owners = "BROKER_POLICY_GATE_PERSONS", "BROKER_POLICY_GATE_OWNERS"
	binary, databaseURL := buildBroker(t), storetest.URL(t)
	issuer := oidctest.New(t)
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	stand, _, _ := policyGateGitHubStand(t, http.StatusNoContent)
	file := func(profiles string) string { return "BROKER_PROFILES_FILE=" + profilesFile(t, profiles) }
	settings := append(bootPolicyEnv(t, databaseURL, stand.Base, issuer.URL()), persons+"="+bootGatePersons, file(bootPolicyProfiles(t, 1)))
	with := func(env ...string) []string { return append(slices.Clone(settings), env...) }
	seedUnconverted(t, settings)

	db := connectToBroker(t, databaseURL)
	stored := func(what string, wantRevisions, wantConversions, wantVersion int) {
		t.Helper()
		var revisions, conversions, version int
		if err := db.QueryRow(testwait.Context(t), `select (select count(*) from policy_revisions), (select count(*) from policy_conversions),
			(select descriptor_version from policy_revisions order by revision desc limit 1)`).Scan(&revisions, &conversions, &version); err != nil {
			t.Fatalf("read the revisions and conversions: %v", err)
		}
		if revisions != wantRevisions || conversions != wantConversions || version != wantVersion {
			t.Fatalf("after %s the store holds %d revisions, the last of descriptor version %d, and %d conversions; want %d, %d and %d",
				what, revisions, version, conversions, wantRevisions, wantVersion, wantConversions)
		}
	}
	serves := func(what string, env []string) string {
		t.Helper()
		broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
		requireHealthy(t, broker.Addr)
		broker.Terminate(t)
		if err := broker.AwaitExit(t); err != nil {
			t.Fatalf("%s: the broker exited %v after its SIGTERM; want 0:\n%s", what, err, broker.Log())
		}
		return broker.Log()
	}
	unconverted := func(what string, env []string) {
		t.Helper()
		if log := serves(what, env); len(recordsWith(log, policy.PolicyUnconvertedMessage, nil)) != 1 {
			t.Fatalf("%s: the broker did not say once that the policy is not converted:\n%s", what, log)
		}
	}
	stored("the revision this deployment starts from", 1, 0, 2)

	unset := []string{persons + "=", owners + "="}
	unconverted("a start on the committed generation", with(unset...))
	stored("a start on the committed generation", 1, 0, 2)
	routine := with(append(unset, file(bootPolicyProfiles(t, 2)))...)
	raiseGeneration(t, binary, with(unset...), routine)
	unconverted("a routine raise", routine)
	stored("a raise without policy_store and without either setting", 2, 0, 2)

	converting := func(apps ...string) string { return file(policytest.PolicyStore(bootPolicyProfiles(t, 3), apps...)) }
	for _, refused := range []struct {
		what string
		env  []string
		says []string
	}{
		{"an opt-in with neither setting", with(append(unset, converting(bootAppCredential))...), []string{persons + " is required", owners}},
		{"an opt-in whose list leaves out the stored App", with(converting()), []string{bootAppCredential + ": the store holds this GitHub App"}},
		{"an opt-in whose list names an App the store does not hold", with(converting(bootAppCredential, "ABSENT_APP")), []string{"ABSENT_APP: policy_store names it"}},
		{"a persons source of neither form", with(persons + "=everyone"), []string{persons + " must name"}},
	} {
		out := runRefusedBroker(t, binary, refused.env...)
		for _, says := range refused.says {
			if !strings.Contains(out, says) {
				t.Fatalf("%s was refused, but its output does not say %q: %s", refused.what, says, out)
			}
		}
		stored(refused.what, 2, 0, 2)
	}
	unconverted("a restart after the refusals", routine)
	stored("a restart after the refusals", 2, 0, 2)

	converted := with(converting(bootAppCredential))
	if log := raiseGeneration(t, binary, routine, converted); len(recordsWith(log, policy.PolicyConversionMessage, nil)) != 1 {
		t.Fatalf("the control, the opt-in with both settings and the right list, did not log one conversion:\n%s", log)
	}
	stored("the control, the opt-in with its inputs", 3, 1, 3)
	if log := serves("a start on the converted generation", converted); len(recordsWith(log, policy.PolicyConversionMessage, nil)) != 0 {
		t.Fatalf("a broker that started on the converted generation logged a conversion of its own:\n%s", log)
	}
	stored("a start on the converted generation", 3, 1, 3)

	last := with(append(unset, file(bootPolicyProfiles(t, 4)))...)
	raiseGeneration(t, binary, converted, last)
	if log := serves("a raise without policy_store after the conversion", last); len(recordsWith(log, policy.PolicyUnconvertedMessage, nil)) != 0 {
		t.Fatalf("a converted store was served as unconverted once the file no longer held policy_store:\n%s", log)
	}
	stored("a raise without policy_store after the conversion", 4, 1, 3)
}

// TestBootRunsSchemaCheck drives the refusal main hands fatal, with the check replaced: the
// schema is embedded in cedarpolicy and no test can edit it, so the seam is policySchemaCheck.
//
//nolint:paralleltest // it replaces a package-level variable that the boot reads.
func TestBootRunsSchemaCheck(t *testing.T) {
	if err := refusePolicySchema(); err != nil {
		t.Fatalf("the Cedar schema this build decides by does not pass its own check: %v", err)
	}
	rejected := errors.New("entity type Workload is declared twice")
	t.Cleanup(func() { policySchemaCheck = cedarpolicy.CheckBuiltSchema })
	policySchemaCheck = func() error { return rejected }

	refusal := refusePolicySchema()
	if refusal == nil {
		t.Fatal("the boot took a schema its own check rejects: a build whose schema the validator rejects decides every request against it, so it must not start")
	}
	if !errors.Is(refusal, rejected) || !strings.Contains(refusal.Error(), "schema") {
		t.Fatalf("the boot's refusal is %q; want it to name the schema check and carry what the check said, so an operator reads which check failed and not only that the broker did not start", refusal)
	}
	// The control is the boot this test exists to rule out: one that runs the same check, logs
	// what it found and starts anyway. It reaches the check and answers no error, so it fails
	// the assertion above, which is the one that decides this test.
	logsAndStarts := func() error {
		if failed := policySchemaCheck(); failed != nil {
			t.Logf("broker: the Cedar schema check failed: %v", failed)
		}
		return nil
	}
	if logsAndStarts() != nil {
		t.Fatal("the control is not the boot that logs and starts: it refused")
	}

	// The authorized path after the refusal: the check this build ships passes, and the boot
	// takes it.
	policySchemaCheck = cedarpolicy.CheckBuiltSchema
	if err := refusePolicySchema(); err != nil {
		t.Fatalf("the boot refuses its own schema after a rejected one: %v", err)
	}
}

const (
	// bootAppStoreName is the stored secret, bootAppCredential the name policy knows it by.
	bootAppStoreName  = "widgets-app"
	bootAppCredential = "WIDGETS_APP"
	bootAppProfile    = "WIDGETS_READ"
	bootAppAccount    = "acme"
)

// gateOwnerTableEnv is BROKER_POLICY_GATE_OWNERS over a fixture table: the person who
// administers each GitHub App credential a rig stores. A conversion reads it for every credential
// it moves and fails closed with none, so every rig that stores an App sets it. Its keys name
// listed App credentials and nothing else, and where a credential's own owner tag already names a
// person the table repeats that person; a tag naming a service or shared gives the conversion no
// administrator, and the table is the only place one can come from (cedarconvert.CheckOwners).
func gateOwnerTableEnv(t *testing.T, owners map[string]string) string {
	t.Helper()
	table, err := json.Marshal(owners)
	if err != nil {
		t.Fatal(err)
	}
	return "BROKER_POLICY_GATE_OWNERS=" + writeTempFile(t, "cipher-owner-table.json", table)
}

// gateOwnerTableGetenv is gateOwnerTableEnv for a loader a test builds in process: the getenv
// policyLoader reads the owner table through, answering that one setting and no other.
func gateOwnerTableGetenv(t *testing.T, owners map[string]string) func(string) string {
	t.Helper()
	_, path, _ := strings.Cut(gateOwnerTableEnv(t, owners), "=")
	return func(name string) string {
		if name == "BROKER_POLICY_GATE_OWNERS" {
			return path
		}
		return ""
	}
}

func bootPolicySecretsFile(t *testing.T) string {
	t.Helper()
	value, err := json.Marshal(policytest.TypeValue(policy.TypeGitHubApp))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeWhole(t, path, `{"secrets": [{"name": "`+testSecretsPrefix+bootAppStoreName+`",
		"tags": {"owner": "`+ada+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`",
		 "`+policy.TagGitHubOwners+`": "`+bootAppAccount+`"},
		"value": `+string(value)+`}]}`)
	return path
}

// bootPolicyProfiles is that deployment's profiles file at generation, before it opts into the
// conversion: one profile of the stored App.
func bootPolicyProfiles(t *testing.T, generation int64) string {
	t.Helper()
	return atGeneration(t, `{"profiles": [{"name": "`+bootAppProfile+`", "source": "`+bootAppCredential+`",
		"github": {"accounts": ["`+bootAppAccount+`"], "permissions": {"metadata": "read"}, "value": "token"}}]}`, generation)
}

// bootPolicyEnv is a deployment that stores one GitHub App credential and serves one profile of
// it, and whose profiles file names that App in policy_store, so its first load of an empty
// database converts and commits. The owner table is set because every conversion reads it, and
// fails closed with none.
func bootPolicyEnv(t *testing.T, databaseURL, githubBase, issuerURL string) []string {
	t.Helper()
	profiles := policytest.PolicyStore(bootPolicyProfiles(t, 1), bootAppCredential)
	return []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + bootPolicySecretsFile(t),
		"BROKER_PROFILES_FILE=" + profilesFile(t, profiles),
		gateOwnerTableEnv(t, map[string]string{bootAppCredential: ada}),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + githubBase,
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_K8S_OIDC_ISSUER=" + issuerURL,
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SIGNIN_ISSUER=" + issuerURL,
		"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + apiAccount,
	}
}

// noGateSettings is where a test boot reads the conversion's two settings: nowhere. None of the
// loaders that take it converts anything, so none asks; one that did would be refused the owner
// table by name rather than converting with no owner.
func noGateSettings(string) string { return "" }

// bootSignedGet calls url with a launcher proof of by. proof.Sign would name by's credential id as
// an enrollment, which every launcher route refuses 401 LAUNCHER_INVALID.
func bootSignedGet(t *testing.T, by launcher, url string) (int, string) {
	t.Helper()
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodGet, url, time.Now())
	if err != nil {
		t.Fatalf("sign the launcher's call to %s: %v", url, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Proof", signed)
	answer, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the broker's answer to GET %s: %v", url, err)
	}
	return answer.StatusCode, string(body)
}

// TestBootServesPolicyRoutesAndRequestDecisions starts the broker a deployment runs, on a
// deployment that stores a GitHub App credential and whose profiles file converts it, and reads
// three things from it: that the conversion committed, which only a cedarsource.Source holding
// every one of its readers can do; that the policy routes answer from the write path the boot
// built, where a boot that wired none answers 404; and that an App operation is decided on the
// live policy and recorded by the decision writer the boot built.
func TestBootServesPolicyRoutesAndRequestDecisions(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	clusterKey := issuer.PublishKey(t, "cluster-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	stand, _, _ := policyGateGitHubStand(t, http.StatusNoContent)
	broker := startBroker(t, brokerOptions{Env: bootPolicyEnv(t, databaseURL, stand.Base, issuer.URL())})
	requireHealthy(t, broker.Addr)

	committed := broker.AwaitRecord(t, policy.PolicyConversionMessage, nil)
	revision, _ := committed["revision"].(float64)
	if revision < 1 {
		t.Fatalf("the conversion line names revision %v; want the revision its commit assigned: %v", committed["revision"], committed)
	}
	if generation, _ := committed["generation"].(float64); generation != 1 {
		t.Fatalf("the conversion committed at generation %v; want the profiles file's own, 1: %v", committed["generation"], committed)
	}

	base := "http://" + broker.Addr
	plain := newPlainBroker(broker.Addr)
	login := machineLoginFor(t, plain, base, ada, "boot-box", accountToken(t, issuer, clusterKey, apiAccount))
	status, exported := bootSignedGet(t, login, base+"/v1/policy")
	if status != http.StatusOK {
		t.Fatalf("GET /v1/policy as %s = %d %s; want 200: a boot that built no policywrite.Service answers 404 with \"this broker holds no policy store\"", ada, status, exported)
	}
	if !strings.Contains(exported, bootAppProfile) {
		t.Fatalf("the policy this broker exports carries no %s row: %s", bootAppProfile, exported)
	}
	// The control for the read above: the same signed caller on a revision no store can hold is
	// refused, so the 200 is the write path answering and not a broker that answers every call.
	if refused, body := bootSignedGet(t, login, base+"/v1/policy/revisions/0"); refused == http.StatusOK {
		t.Fatalf("GET /v1/policy/revisions/0 = 200 %s; want a refusal", body)
	}

	dispatchToken := accountToken(t, issuer, clusterKey, apiAccount)
	operation, answered := plain.callAs(t, http.MethodPost, "/v1/github/app-operations", dispatchToken, "application/json", `{"operation":"getApp"}`)
	if operation != http.StatusForbidden || answered["code"] != "APP_REPOSITORY_NOT_PERMITTED" {
		t.Fatalf("POST /v1/github/app-operations as %s = %d %v; want 403 APP_REPOSITORY_NOT_PERMITTED, the answer of a route holding the live policy that no binding profile names", dispatchCaller, operation, answered)
	}
	db := connectToBroker(t, databaseURL)
	testwait.Until(t, "the decision writer to record the App operation it decided", func() (string, bool) {
		var recorded int
		if err := db.QueryRow(testwait.Context(t), `select count(*) from github_request_decisions where route='app-operation'`).Scan(&recorded); err != nil {
			t.Fatalf("count the recorded App-operation decisions: %v", err)
		}
		return fmt.Sprintf("%d recorded App-operation decisions", recorded), recorded == 1
	})
}

// TestBootPolicySourceCarriesEveryGateReader reads the cedarsource.Source the boot builds, on the
// deployment above, and pairs the five readers that decide whether a conversion can commit with
// what they decide: with all five, the boot of TestBootServesPolicyRoutesAndRequestDecisions
// converts and commits on these very settings; with Evidence, Gate or Owners dropped, the same
// source converts nothing and fails closed, naming the reader it lacks.
func TestBootPolicySourceCarriesEveryGateReader(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	databaseURL := storetest.URL(t)
	stand, _, _ := policyGateGitHubStand(t, http.StatusNoContent)
	issuer := oidctest.New(t)
	settings := map[string]string{}
	for _, entry := range append(productionEnv(t, bootPolicyEnv(t, databaseURL, stand.Base, issuer.URL())),
		bootPolicyEnv(t, databaseURL, stand.Base, issuer.URL())...) {
		key, value, _ := strings.Cut(entry, "=")
		settings[key] = value
	}
	// A project source, so Projects is the reader a deployment that has one gives: with none the
	// boot leaves it nil on purpose, and each principal keeps the facts the evidence recorded. It
	// answers, since a source the comparison cannot read stops the conversion.
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	settings["BROKER_PROJECT_ACCESS_URL"] = dispatch.URL
	settings["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = writeTempFile(t, "project-access-token", []byte(dispatch.Token))
	getenv := func(key string) string { return settings[key] }

	cfg, err := config.Load(getenv)
	if err != nil {
		t.Fatalf("load this deployment's settings: %v", err)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		t.Fatalf("open the broker's database: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the broker's database: %v", err)
	}
	backend, err := backends.Lookup(cfg.Secrets.Store())
	if err != nil {
		t.Fatal(err)
	}
	opened, err := backend.OpenStore(ctx, cfg.Secrets, secretstore.OpenEnv{Log: slog.Default(), Database: st.SecretStoreDatabase(), Now: time.Now})
	if err != nil {
		t.Fatalf("open the secret store: %v", err)
	}
	if opened.Close != nil {
		t.Cleanup(func() { _ = opened.Close() })
	}
	profiles, err := readProfiles(cfg.ProfilesFile, serviceNames(cfg))
	if err != nil {
		t.Fatalf("read the profiles file: %v", err)
	}
	registry := metrics.New()
	loader := policyLoader(cfg, st, opened.Store, profiles, registry,
		newGroupReader(cfg, "", &secrets.OwnGoogleCredential{}),
		newGitHubApp(cfg, secrets.NewRetry(registry), newKMS()),
		projectAccessClient(cfg.ProjectAccessURL, cfg.ProjectAccessTokenFile, cfg.ProjectAccessTestFailureTTL),
		getenv)
	source, ok := loader.Policies.(*cedarsource.Source)
	if !ok {
		t.Fatalf("the boot's policy store is %T; want the one cedarsource.Source this process decides from", loader.Policies)
	}
	for _, reader := range []struct {
		name    string
		missing bool
	}{
		{"Repositories", source.Repositories == nil},
		{"Projects", source.Projects == nil},
		{"Evidence", source.Evidence == nil},
		{"Gate", source.Gate == nil},
		{"Owners", source.Owners == nil},
	} {
		if reader.missing {
			t.Errorf("the source the boot builds has no %s reader; the conversion cannot commit without it", reader.name)
		}
	}
	if t.Failed() {
		return
	}

	// The half the controls below are measured against: the same source, un-mutated, converting
	// the same input. Without it a control shows a failure but not that dropping the reader
	// caused it.
	raw, err := loader.Load(ctx)
	if err != nil {
		t.Fatalf("load this deployment's policy, the input the conversion reads: %v", err)
	}
	change, err := source.Convert(ctx, raw)
	if err != nil {
		t.Fatalf("the source the boot builds converted nothing on a deployment that stores an App credential: %v", err)
	}
	if change == nil {
		t.Fatalf("the conversion wrote no change on a deployment that stores %s and serves a profile of it; want the credential moved", bootAppCredential)
	}

	// The controls: the same source and the same input, each with one of the readers whose absence
	// the conversion refuses on by itself. ErrGateDifference has other producers — a gate that
	// found a difference or could not read a source — so each control also requires the sentence
	// only its own dropped-reader branch writes (cedarsource.Source.Convert). Without that, a
	// Convert broken to refuse everything passes every control.
	for _, control := range []struct {
		name, says string
		drop       func(*cedarsource.Source)
	}{
		{"no evidence of what it must preserve", "reads no recorded decisions", func(s *cedarsource.Source) { s.Evidence = nil }},
		{"no gate to compare", "runs no gate", func(s *cedarsource.Source) { s.Gate = nil }},
		{"no owner table to read", "reads no approved owner table", func(s *cedarsource.Source) { s.Owners = nil }},
	} {
		t.Run(control.name, func(t *testing.T) {
			broken := *source
			control.drop(&broken)
			change, err := broken.Convert(ctx, raw)
			if !errors.Is(err, cedarsource.ErrGateDifference) {
				t.Fatalf("a conversion with %s answered %v, %v; want it to fail closed, where the same source and input just converted", control.name, change, err)
			}
			if !strings.Contains(err.Error(), control.says) {
				t.Fatalf("a conversion with %s refused %q; want it to name the reader it lacks (%q), not some other difference the gate found", control.name, err, control.says)
			}
			if change != nil {
				t.Fatalf("a conversion with %s wrote %v; want nothing", control.name, change)
			}
		})
	}
}

// TestBootTellsAnEmptyConversionFromNoConversion: a deployment that stores no GitHub App and whose
// profiles file states that (policy_store with an empty list) commits a conversion that moves no
// credential, once the comparison has run with its controls on that empty population. An owner's
// change can then leave the revision holding no row at all, and nothing but the store's own record
// tells that state from a revision before any conversion. A GitHub App created there has no
// credential row, and is refused credential-not-in-policy-store until its owner writes one, though
// a later profiles file, with no policy_store, holds a profile that the rules before the conversion
// would serve it by.
//
// The boot is where the record's reader is wired. Its controls are the two loaders that lack it: one
// that carries no reader is refused by name, and one whose reader answers no is refused over this
// head and never serves the App from the tags.
//
// The boot reads the record once more, before the proxy's rules and so before any policy row. A record
// of a conversion this build does not know ends the start there, by that conversion's name, also where
// a row of that release needs a setting that this process lacks. Its controls, in testdata/mutants, are
// cipherd-proxy-start-ignores-the-conversion-record.patch and
// cipherd-conversion-record-read-after-the-proxy-rows.patch.
func TestBootTellsAnEmptyConversionFromNoConversion(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const created = "WIDGETS_APP"
	st, local := storetest.Open(t), memory.New(policytest.Secret("KEY", ada, policy.TierAgent, "value"))
	cfg := config.Config{PolicyConfiguration: policy.Configuration{Prefix: policytest.Prefix}, Secrets: awsSecretsConfig(t, policytest.Prefix),
		PolicyGatePersons: bootGatePersons}
	built := func(file string) policy.Loader {
		return policyLoader(cfg, st, local, policytest.Profiles(t, file), metrics.New(), nil, secrets.GitHubApp{}, nil,
			gateOwnerTableGetenv(t, map[string]string{}))
	}

	loader := built(policytest.PolicyStore(atGeneration(t, policytest.ProfilesFile(), 1)))
	if loader.Converted == nil {
		t.Fatal("the boot's loader carries no Converted: a load cannot then tell an empty conversion from no conversion")
	}
	if _, err := policy.NewCurrent(ctx, loader, time.Hour); err != nil {
		t.Fatalf("the load of a file that states the deployment has no App, on a store that holds none: %v", err)
	}
	switch converted, err := loader.Converted(ctx); {
	case err != nil:
		t.Fatalf("read whether the conversion committed: %v", err)
	case !converted:
		t.Fatal("the load committed no conversion; a deployment that states it has no App records one that moves nothing")
	}

	local.Put(policytest.TypeSecret(created, policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	later := atGeneration(t, policytest.ProfilesFile(policytest.AppProfile(created)), 2)
	if err := policytest.ActivateLoader(ctx, built(later), st, nil); err != nil {
		t.Fatalf("activate the later profiles file: %v", err)
	}
	refused := func(what string) *policy.Current {
		t.Helper()
		current, err := policy.NewCurrent(ctx, built(later), time.Hour)
		if err != nil {
			t.Fatalf("load %s: %v", what, err)
		}
		if _, served := current.Get().Secrets[created]; served {
			t.Fatalf("%s is served %s; want it refused until its owner writes its row", created, what)
		}
		// Set.Refused keys a profile's refusal "profile:" and the profile's name, and this App is
		// served by a profile of its own name, so that is the key its refusal gets.
		if reason := current.Get().Refused["profile:"+created].Reason; reason != policy.ReasonCredentialNotInPolicyStore {
			t.Fatalf("%s is refused %q %s; want %s", created, reason, what, policy.ReasonCredentialNotInPolicyStore)
		}
		return current
	}
	after := refused("after an empty conversion")

	policytest.RemoveEveryPolicyRow(ctx, t, st, after, built(later).Policies)
	head, err := st.PolicyHead(ctx)
	if err != nil {
		t.Fatalf("read the policy head after the removal: %v", err)
	}
	rows, err := store.ReadPolicyRows(ctx, st.Pool, head.Revision)
	if err != nil {
		t.Fatalf("read the rows the removal left: %v", err)
	}
	if held := len(rows.Credentials) + len(rows.Profiles) + len(rows.Policies); held != 0 {
		t.Fatalf("the removal left %d rows; the record alone can only be shown to decide where none are left", held)
	}
	refused("once the converted store holds no row at all")

	unwired := built(later)
	unwired.Converted = nil
	if _, err := policy.NewCurrent(ctx, unwired, time.Hour); !errors.Is(err, policy.ErrConversionRecordUnwired) {
		t.Fatalf("a loader with no reader of the record = %v; want it refused, since it would read this store as unconverted", err)
	}
	blind := built(later)
	blind.Converted = func(context.Context) (bool, error) { return false, nil }
	if _, err := policy.NewCurrent(ctx, blind, time.Hour); !errors.Is(err, policy.ErrHeadConversionUnrecorded) {
		t.Fatalf("a load over this head whose record says no conversion = %v; want it refused and never served from the tags", err)
	}

	starts := func() error {
		_, _, err := proxyRulesAtHead(ctx, cfg, st, policytest.Profiles(t, later))
		return err
	}
	if err := starts(); err != nil {
		t.Fatalf("the proxy's rules on a store that records this build's own conversion: %v", err)
	}
	// A profile behind a kind of its own needs the airlock's settings, and cfg has none of them. So this
	// row alone refuses the start, for another reason than the record does.
	const laterApp, laterRead = "LATER_APP", "LATER_READ"
	kind, err := policyrev.EncodePrivateKind(proxyrules.Kind{Name: policyrev.PrivateKindName(laterRead), Hosts: []string{"api.github.com"},
		Ways: []string{proxyrules.WaySwap, proxyrules.WayMint}})
	if err != nil {
		t.Fatalf("encode the kind of %s: %v", laterRead, err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into cedar_credentials (name, added_revision, store_id, attributes, change_id)
		values ($1, $2, 'later-app', '{"kind": "github-app", "tier": "agent"}', (select change_id from policy_conversions where name = 'github-apps'))`,
		laterApp, head.Revision); err != nil {
		t.Fatalf("write the later release's credential: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into cedar_profiles (name, added_revision, credential, github, proxy_kind, private_kind, change_id)
		values ($1, $2, $3, '{"value": "token", "accounts": ["acme"], "permissions": {"contents": "read"}}', $4, $5,
			(select change_id from policy_conversions where name = 'github-apps'))`,
		laterRead, head.Revision, laterApp, policyrev.PrivateKindName(laterRead), kind); err != nil {
		t.Fatalf("write the later release's profile: %v", err)
	}
	if err := starts(); err == nil || errors.Is(err, policy.ErrConversionUnknown) || !strings.Contains(err.Error(), laterRead) {
		t.Fatalf("the proxy's rules over %s, without the airlock's settings = %v; want the start refused for that profile", laterRead, err)
	}
	const unknown = "fixture-later-conversion"
	if _, err := st.Pool.Exec(ctx, `insert into policy_conversions (name, revision, change_id)
		select $1, revision, change_id from policy_conversions where name = 'github-apps'`, unknown); err != nil {
		t.Fatalf("record the later conversion: %v", err)
	}
	if err := starts(); !errors.Is(err, policy.ErrConversionUnknown) || !strings.Contains(err.Error(), unknown) {
		t.Fatalf("the proxy's rules on a store that records %s = %v; want the start refused by that name, and not for %s", unknown, err, laterRead)
	}
}
