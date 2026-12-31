package config

import (
	"fmt"
	"maps"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testwait"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

const signInSecret = "do-not-print-this-client-secret"

var signInSecretFile string

func TestMain(m *testing.M) { os.Exit(runWithASignInSecretFile(m)) }

func runWithASignInSecretFile(m *testing.M) int {
	dir, err := os.MkdirTemp("", "broker-config-signin")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	signInSecretFile = dir + "/client-secret"
	if err := os.WriteFile(signInSecretFile, []byte("\n  "+signInSecret+"  \n"), 0o600); err != nil {
		panic(err)
	}
	return testwait.Run(m)
}

func validEnv() map[string]string {
	return map[string]string{
		"BROKER_DATABASE_URL":              "postgres://x",
		"BROKER_PUBLIC_URL":                "https://secrets.internal.example",
		"BROKER_MACHINE_LOGIN_URL":         "https://dispatch.internal.example/credentials/machine",
		"BROKER_SECRETS_PREFIX":            "example/agent-secrets/",
		"BROKER_SECRETS_KMS_KEY_ARN":       "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		"BROKER_SIGNIN_ISSUER":             "https://accounts.example.com",
		"BROKER_SIGNIN_CLIENT_ID":          "broker-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": signInSecretFile,
		"BROKER_SIGNIN_DOMAIN":             "example.com",
	}
}

func TestLoadManagedPodWorkerProtection(t *testing.T) {
	const worker = `{"fixture":{"api":"https://kubernetes.example.com","audience":"fixture-cipher","namespaces":["engineering"],"name_prefix":"personal-","class_annotation":"example.com/class","class_value":"personal","owner_annotation":"example.com/owner","owner_issuer":"https://accounts.example.com","launcher_annotation":"example.com/launcher","session_label":"example.com/session"`
	const pins = `
		{"policy":{"name":"protected-pod-v1-write","uid":"write-policy","generation":2},"binding":{"name":"protected-pod-v1-write","uid":"write-binding","generation":4}},
		{"policy":{"name":"protected-pod-v1-scheduling","uid":"scheduling-policy","generation":4},"binding":{"name":"protected-pod-v1-scheduling","uid":"scheduling-binding","generation":3}},
		{"policy":{"name":"protected-pod-v1-stream","uid":"stream-policy","generation":3},"binding":{"name":"protected-pod-v1-stream","uid":"stream-binding","generation":2}}`
	const protection = `,"protection":[` + pins + `,
		{"policy":{"name":"protected-pod-v1-service-proxy","uid":"service-proxy-policy","generation":2},"binding":{"name":"protected-pod-v1-service-proxy","uid":"service-proxy-binding","generation":5}}]`
	for _, tc := range []struct {
		name, settings string
		refused        bool
	}{
		{"with protection", worker + protection + `}}`, false},
		{"without protection or Engineering settings", worker + `}}`, true},
		{"with a pin of no uid", worker + strings.Replace(protection, `"uid":"stream-binding"`, `"uid":""`, 1) + `}}`, true},
		{"with a pin of generation 0", worker + strings.Replace(protection, `"uid":"stream-binding","generation":2`, `"uid":"stream-binding","generation":0`, 1) + `}}`, true},
		{"with a policy named twice", worker + strings.Replace(protection, `{"policy":{"name":"protected-pod-v1-stream"`, `{"policy":{"name":"protected-pod-v1-write"`, 1) + `}}`, true},
		{"with a binding named twice", worker + strings.Replace(protection, `"binding":{"name":"protected-pod-v1-stream"`, `"binding":{"name":"protected-pod-v1-write"`, 1) + `}}`, true},
		{"with no service proxy pin", worker + `,"protection":[` + pins + `]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := validEnv()
			values["BROKER_K8S_OIDC_ISSUER"] = "fixture=https://issuer.example.com"
			values["BROKER_K8S_OIDC_AUDIENCE"] = "fixture-cipher"
			values["BROKER_PERSON_ROSTER_GROUPS"] = "engineering=engineering@example.com"
			values["BROKER_PERSON_POD_ISSUER"] = "fixture"
			values["BROKER_PERSON_POD_API"] = "https://kubernetes.example.com"
			values["BROKER_PERSON_POD_ACCOUNT"] = "pod-reader@fixture.iam.gserviceaccount.com"
			values["BROKER_DIRECTORY_ACCOUNT"] = "directory-reader@fixture.iam.gserviceaccount.com"
			values["BROKER_PERSON_DOMAIN"] = "example.com"
			values["BROKER_MANAGED_PERSON_PODS"] = tc.settings
			_, err := Load(env(values))
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "BROKER_MANAGED_PERSON_PODS") || !strings.Contains(err.Error(), "protection") {
					t.Fatalf("startup with an incomplete managed Pod worker returned %v, want an error about missing protection", err)
				}
			} else if err != nil {
				t.Fatalf("startup with a protected Pod worker returned %v", err)
			}
		})
	}
}

func TestLoadManagedPodLegacyOwnerLabelMode(t *testing.T) {
	const worker = `{"fixture":{"api":"https://kubernetes.example.com","audience":"fixture-cipher","namespaces":["engineering"],"name_prefix":"personal-","class_annotation":"example.com/class","class_value":"personal","owner_annotation":"example.com/owner","owner_issuer":"https://accounts.example.com","launcher_annotation":"example.com/launcher","session_label":"example.com/session","protection":[
		{"policy":{"name":"protected-pod-v1-write","uid":"write-policy","generation":2},"binding":{"name":"protected-pod-v1-write","uid":"write-binding","generation":4}},
		{"policy":{"name":"protected-pod-v1-scheduling","uid":"scheduling-policy","generation":4},"binding":{"name":"protected-pod-v1-scheduling","uid":"scheduling-binding","generation":3}},
		{"policy":{"name":"protected-pod-v1-stream","uid":"stream-policy","generation":3},"binding":{"name":"protected-pod-v1-stream","uid":"stream-binding","generation":2}},
		{"policy":{"name":"protected-pod-v1-service-proxy","uid":"service-proxy-policy","generation":2},"binding":{"name":"protected-pod-v1-service-proxy","uid":"service-proxy-binding","generation":5}}]`
	const cutover = `,"legacy_owner_label_cutover":"2030-01-02T00:00:00Z"`
	for _, tc := range []struct {
		name, settings, refusal string
	}{
		{"no mode", worker + cutover + `}}`, ""},
		{"deny", worker + cutover + `,"legacy_owner_label_mode":"deny"}}`, ""},
		{"warn with a cutover", worker + cutover + `,"legacy_owner_label_mode":"warn"}}`, ""},
		{"warn with no cutover", worker + `,"legacy_owner_label_mode":"warn"}}`, "needs legacy_owner_label_cutover"},
		{"an unknown mode", worker + cutover + `,"legacy_owner_label_mode":"audit"}}`, "legacy_owner_label_mode must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := validEnv()
			values["BROKER_K8S_OIDC_ISSUER"] = "fixture=https://issuer.example.com"
			values["BROKER_K8S_OIDC_AUDIENCE"] = "fixture-cipher"
			values["BROKER_PERSON_ROSTER_GROUPS"] = "engineering=engineering@example.com"
			values["BROKER_PERSON_POD_ISSUER"] = "fixture"
			values["BROKER_PERSON_POD_API"] = "https://kubernetes.example.com"
			values["BROKER_PERSON_POD_ACCOUNT"] = "pod-reader@fixture.iam.gserviceaccount.com"
			values["BROKER_DIRECTORY_ACCOUNT"] = "directory-reader@fixture.iam.gserviceaccount.com"
			values["BROKER_PERSON_DOMAIN"] = "example.com"
			values["BROKER_MANAGED_PERSON_PODS"] = tc.settings
			_, err := Load(env(values))
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("startup with legacy mode %s returned %v", tc.name, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "BROKER_MANAGED_PERSON_PODS") || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("startup with %s returned %v, want a refusal saying %q", tc.name, err, tc.refusal)
			}
		})
	}
}

func TestLoadManagedPodEngineeringWorkerProtection(t *testing.T) {
	const engineering = `{"fixture":{"api":"https://kubernetes.example.com","audience":"fixture-cipher","namespaces":["engineering"],"name_prefix":"personal-","class_annotation":"example.com/class","owner_annotation":"example.com/owner","launcher_annotation":"example.com/launcher","engineering_role":{"launch_api":"launch.example.com/v1","release_config_map":"engineering-session-launch","exchange_audience":"fixture-exchange","service_account_uid":"fixture-engineering-uid"}`
	const personal = `,"class_value":"personal","owner_issuer":"https://accounts.example.com","session_label":"example.com/session"`
	const pins = `
		{"policy":{"name":"protected-pod-v1-write","uid":"write-policy","generation":2},"binding":{"name":"protected-pod-v1-write","uid":"write-binding","generation":4}},
		{"policy":{"name":"protected-pod-v1-scheduling","uid":"scheduling-policy","generation":4},"binding":{"name":"protected-pod-v1-scheduling","uid":"scheduling-binding","generation":3}},
		{"policy":{"name":"protected-pod-v1-stream","uid":"stream-policy","generation":3},"binding":{"name":"protected-pod-v1-stream","uid":"stream-binding","generation":2}}`
	const protection = `,"protection":[` + pins + `,
		{"policy":{"name":"protected-pod-v1-service-proxy","uid":"service-proxy-policy","generation":2},"binding":{"name":"protected-pod-v1-service-proxy","uid":"service-proxy-binding","generation":5}}]`
	for _, tc := range []struct {
		name, settings string
		refused        bool
	}{
		{"Engineering only", engineering + `}}`, false},
		{"Engineering with personal settings", engineering + personal + protection + `}}`, false},
		{"Engineering with personal settings and a pin of no uid", engineering + personal + strings.Replace(protection, `"uid":"stream-binding"`, `"uid":""`, 1) + `}}`, true},
		{"Engineering with personal settings and a binding named twice", engineering + personal + strings.Replace(protection, `"binding":{"name":"protected-pod-v1-stream"`, `"binding":{"name":"protected-pod-v1-write"`, 1) + `}}`, true},
		{"Engineering with personal settings and no service proxy pin", engineering + personal + `,"protection":[` + pins + `]}}`, true},
		{"Engineering with an empty protection list", engineering + `,"protection":[]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := validEnv()
			values["BROKER_K8S_OIDC_ISSUER"] = "fixture=https://issuer.example.com"
			values["BROKER_K8S_OIDC_AUDIENCE"] = "fixture-cipher"
			values["BROKER_EXCHANGE_K8S_AUDIENCE"] = "fixture-exchange"
			values["BROKER_EXCHANGE_K8S_ISSUER"] = "fixture"
			values["BROKER_PERSON_ROSTER_GROUPS"] = "engineering=engineering@example.com"
			values["BROKER_PERSON_POD_ISSUER"] = "fixture"
			values["BROKER_PERSON_POD_API"] = "https://kubernetes.example.com"
			values["BROKER_PERSON_POD_ACCOUNT"] = "pod-reader@fixture.iam.gserviceaccount.com"
			values["BROKER_DIRECTORY_ACCOUNT"] = "directory-reader@fixture.iam.gserviceaccount.com"
			values["BROKER_PERSON_DOMAIN"] = "example.com"
			values["BROKER_MANAGED_PERSON_PODS"] = tc.settings
			_, err := Load(env(values))
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "BROKER_MANAGED_PERSON_PODS") || !strings.Contains(err.Error(), "protection") {
					t.Fatalf("startup with a malformed protection list beside engineering_role returned %v, want a refusal naming protection", err)
				}
			} else if err != nil {
				t.Fatalf("startup with %s returned %v", tc.name, err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRequiresDatabaseURL(t *testing.T) {
	e := validEnv()
	delete(e, "BROKER_DATABASE_URL")
	_, err := Load(env(e))
	if err == nil || !strings.Contains(err.Error(), "BROKER_DATABASE_URL") {
		t.Fatalf("expected BROKER_DATABASE_URL refusal, got %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheMachineLoginURLIsOptionalAndHeldToItsForm(t *testing.T) {
	for _, v := range []string{"/credentials/machine", "dispatch.example/credentials/machine", "ftp://dispatch.example/x", "https:///x"} {
		e := validEnv()
		e["BROKER_MACHINE_LOGIN_URL"] = v
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_MACHINE_LOGIN_URL") {
			t.Errorf("Load(BROKER_MACHINE_LOGIN_URL=%q) = %v, want a refusal naming it", v, err)
		}
	}
	for _, unset := range []string{"", "   "} {
		e := validEnv()
		e["BROKER_MACHINE_LOGIN_URL"] = unset
		cfg, err := Load(env(e))
		if err != nil || cfg.MachineLoginURL != "" {
			t.Errorf("Load(BROKER_MACHINE_LOGIN_URL=%q) = (%q, %v), want a broker that starts with no machine login page", unset, cfg.MachineLoginURL, err)
		}
	}
	e := validEnv()
	delete(e, "BROKER_MACHINE_LOGIN_URL")
	if cfg, err := Load(env(e)); err != nil || cfg.MachineLoginURL != "" {
		t.Fatalf("Load with no BROKER_MACHINE_LOGIN_URL = (%q, %v), want a broker that starts with no machine login page", cfg.MachineLoginURL, err)
	}
	cfg, err := Load(env(validEnv()))
	if err != nil || cfg.MachineLoginURL != "https://dispatch.internal.example/credentials/machine" {
		t.Fatalf("Load = (%q, %v), want the machine login URL", cfg.MachineLoginURL, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDispatchSignInSwitchIsOnOrOff(t *testing.T) {
	for _, row := range []struct {
		value string
		set   bool
		want  bool
	}{
		{set: false, want: false},
		{value: "", set: true, want: false},
		{value: "  ", set: true, want: false},
		{value: "on", set: true, want: true},
	} {
		e := validEnv()
		if row.set {
			e["BROKER_DISPATCH_SIGNIN"] = row.value
		}
		if cfg, err := Load(env(e)); err != nil || cfg.DispatchSignIn != row.want {
			t.Errorf("Load(BROKER_DISPATCH_SIGNIN=%q, set %t) = (%t, %v), want %t", row.value, row.set, cfg.DispatchSignIn, err, row.want)
		}
	}
	for _, bad := range []string{"off", "ON", "true", "1", "yes"} {
		e := validEnv()
		e["BROKER_DISPATCH_SIGNIN"] = bad
		want := "BROKER_DISPATCH_SIGNIN must be on or unset, got " + strconv.Quote(bad)
		if _, err := Load(env(e)); err == nil || err.Error() != want {
			t.Errorf("Load(BROKER_DISPATCH_SIGNIN=%q) = %v, want %q", bad, err, want)
		}
	}
	e := validEnv()
	e["BROKER_DISPATCH_SIGNIN"] = "on"
	delete(e, "BROKER_MACHINE_LOGIN_URL")
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_DISPATCH_SIGNIN=on needs BROKER_MACHINE_LOGIN_URL") {
		t.Errorf("Load(BROKER_DISPATCH_SIGNIN=on, no BROKER_MACHINE_LOGIN_URL) = %v, want a refusal naming both", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheUppercaseNamesSwitchIsOnOrOff(t *testing.T) {
	for _, row := range []struct {
		value string
		set   bool
		off   bool
	}{
		{set: false, off: false},
		{value: "", set: true, off: false},
		{value: "on", set: true, off: false},
		{value: "off", set: true, off: true},
	} {
		e := validEnv()
		if row.set {
			e["BROKER_UPPERCASE_NAMES"] = row.value
		}
		if cfg, err := Load(env(e)); err != nil || cfg.PolicyConfiguration.UppercaseNamesOff != row.off {
			t.Errorf("Load(BROKER_UPPERCASE_NAMES=%q, set %t) = (uppercase names off %t, %v), want off %t", row.value, row.set, cfg.PolicyConfiguration.UppercaseNamesOff, err, row.off)
		}
	}
	for _, bad := range []string{"yes", "ON", " off", "false"} {
		e := validEnv()
		e["BROKER_UPPERCASE_NAMES"] = bad
		want := "BROKER_UPPERCASE_NAMES must be on, off or unset, got " + strconv.Quote(bad)
		if _, err := Load(env(e)); err == nil || err.Error() != want {
			t.Errorf("Load(BROKER_UPPERCASE_NAMES=%q) = %v, want %q", bad, err, want)
		}
	}
}

func TestLoadKeepsTheAzureProjectedTokenPathForEachRelease(t *testing.T) {
	for _, row := range []struct{ configured, want string }{
		{"", "/var/run/secrets/azure/tokens/azure-identity-token"},
		{"/not-mounted-at-boot/azure-token", "/not-mounted-at-boot/azure-token"},
	} {
		e := validEnv()
		e["BROKER_AZURE_TOKEN_FILE"] = row.configured
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.AzureTokenFile != row.want {
			t.Errorf("AzureTokenFile = %q, want %q", cfg.AzureTokenFile, row.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadLimitsAzureLoginToOneNamedSecret(t *testing.T) {
	for _, name := range []string{"", "AZURE_LOGIN", "azure.acme.login"} {
		e := validEnv()
		e["BROKER_AZURE_LOGIN_SECRET"] = name
		cfg, err := Load(env(e))
		if err != nil || cfg.PolicyConfiguration.AzureLoginSecret != name {
			t.Fatalf("Load PolicyConfiguration.AzureLoginSecret = %q, %v, want %q", cfg.PolicyConfiguration.AzureLoginSecret, err, name)
		}
	}
	for _, name := range []string{"azure-login", "AZURE__LOGIN", " AZURE_LOGIN", "AZURE_LOGIN OTHER_LOGIN", "azure.ac_me.login", "azure"} {
		e := validEnv()
		e["BROKER_AZURE_LOGIN_SECRET"] = name
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_AZURE_LOGIN_SECRET") {
			t.Fatalf("Load an invalid Azure login secret name = %v, want refusal naming the setting", err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheAzureIssuerSettingTakesAnHTTPSURL(t *testing.T) {
	for _, issuer := range []string{"", "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/cipher"} {
		e := validEnv()
		e["BROKER_AZURE_ISSUER"] = issuer
		cfg, err := Load(env(e))
		if err != nil || cfg.AzureIssuer != issuer {
			t.Fatalf("Load AzureIssuer = %q, %v, want %q", cfg.AzureIssuer, err, issuer)
		}
	}
	for _, issuer := range []string{"http://example.test", "container.googleapis.com", "https://"} {
		e := validEnv()
		e["BROKER_AZURE_ISSUER"] = issuer
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_AZURE_ISSUER") {
			t.Fatalf("Load(BROKER_AZURE_ISSUER=%q) = %v, want a refusal naming the setting", issuer, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestServiceAccountBindingSettingIsRead(t *testing.T) {
	const (
		dev   = "dev-aditya@example-identities.iam.gserviceaccount.com"
		admin = "gcp-admin@example-project.iam.gserviceaccount.com"
	)
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.PolicyConfiguration.ServiceAccounts) != 0 {
		t.Fatalf("ServiceAccounts = %v, want no binding when BROKER_SERVICE_ACCOUNT_SECRETS is unset", cfg.PolicyConfiguration.ServiceAccounts)
	}

	e := validEnv()
	e["BROKER_SERVICE_ACCOUNT_SECRETS"] = " DEV_PERSON=" + dev + "\tGCP_ADMIN=" + admin + "\ngcp.acme.admin=" + admin + "\n"
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"DEV_PERSON": dev, "GCP_ADMIN": admin, "gcp.acme.admin": admin}; !maps.Equal(cfg.PolicyConfiguration.ServiceAccounts, want) {
		t.Fatalf("ServiceAccounts = %v, want %v", cfg.PolicyConfiguration.ServiceAccounts, want)
	}

	e = validEnv()
	e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "DEV_PERSON=" + dev + " DEV_PERSON_2=" + dev
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"DEV_PERSON": dev, "DEV_PERSON_2": dev}; !maps.Equal(cfg.PolicyConfiguration.ServiceAccounts, want) {
		t.Fatalf("ServiceAccounts with one account on two secrets = %v, want %v", cfg.PolicyConfiguration.ServiceAccounts, want)
	}

	for _, row := range []struct{ entry, want string }{
		{"DEV_PERSON", "must be <SECRET NAME>=<account email> entries"},
		{"dev-aditya=" + dev, "not an agent secret name"},
		{"gcp.ac_me.admin=" + admin, "not an agent secret name"},
		{"DEV_PERSON=aditya@example.com", "user-managed Google service account"},
		{"DEV_PERSON=service-123456789012@gcp-sa-example.iam.gserviceaccount.com", "Google-managed service agent"},
		{"DEV_PERSON=" + admin, "names the secret DEV_PERSON twice"},
	} {
		e := validEnv()
		e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "DEV_PERSON=" + dev + " " + row.entry
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_SERVICE_ACCOUNT_SECRETS ") ||
			!strings.Contains(err.Error(), row.want) || !strings.Contains(err.Error(), strconv.Quote(row.entry)) {
			t.Errorf("Load(BROKER_SERVICE_ACCOUNT_SECRETS with %q) = %v, want a refusal naming the setting, the entry and %q", row.entry, err, row.want)
		}
	}
}

func TestGoogleMintSourceRequiresADeployedTarget(t *testing.T) {
	const source = "broker-source@example-project.iam.gserviceaccount.com"
	e := validEnv()
	e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "OTHER=other-target@example-project.iam.gserviceaccount.com"
	e["BROKER_SERVICE_ACCOUNT_MINT_SOURCES"] = "MISSING=" + source
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "MISSING has no target") {
		t.Fatalf("config for an unbound mint source: %v; want a refusal before the broker starts", err)
	}
}

func TestGoogleMintSourceConfiguration(t *testing.T) {
	const source = "broker-source@example-project.iam.gserviceaccount.com"
	const target = "target-reader@example-project.iam.gserviceaccount.com"
	e := validEnv()
	e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "READER=" + target
	for _, tc := range []struct {
		setting string
		wantErr string
		want    string
	}{
		{setting: ""},
		{setting: "READER=" + source, want: source},
		{setting: "READER=" + target, wantErr: "its own target"},
		{setting: "READER=service-123456789012@gcp-sa-example.iam.gserviceaccount.com", wantErr: "Google-managed service agent"},
		{setting: "READER=" + source + " READER=" + source, wantErr: "names the secret READER twice"},
	} {
		e["BROKER_SERVICE_ACCOUNT_MINT_SOURCES"] = tc.setting
		cfg, err := Load(env(e))
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Load with mint source %q = %v, want %q", tc.setting, err, tc.wantErr)
			}
			continue
		}
		if got := cfg.PolicyConfiguration.GoogleMintSources["READER"]; err != nil || got != tc.want {
			t.Errorf("Load with mint source %q = %q, %v; want %q", tc.setting, got, err, tc.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestKMSAppBindingSettingIsRead(t *testing.T) {
	const version = "projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/legion/cryptoKeyVersions/1"
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KMSAppSecrets != nil {
		t.Fatalf("KMSAppSecrets = %v, want nil when BROKER_KMS_APP_SECRETS is unset", cfg.KMSAppSecrets)
	}
	e := validEnv()
	e["BROKER_KMS_APP_SECRETS"] = " github.legion=" + version + "\tLEGION_APP=" + version + "\n"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"github.legion": version, "LEGION_APP": version}; !maps.Equal(cfg.KMSAppSecrets, want) {
		t.Fatalf("KMSAppSecrets = %v, want %v", cfg.KMSAppSecrets, want)
	}
	for _, entry := range []string{
		"github.legion",
		"github.le_gion=" + version,
		"github.mallory=projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/legion",
		"github.mallory=" + version + "/",
		"github.legion=" + version,
	} {
		e := validEnv()
		e["BROKER_KMS_APP_SECRETS"] = "github.legion=" + version + " " + entry
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_KMS_APP_SECRETS ") || !strings.Contains(err.Error(), strconv.Quote(entry)) {
			t.Errorf("Load(BROKER_KMS_APP_SECRETS with %q) = %v, want a refusal naming the setting and the entry", entry, err)
		}
	}
}

func TestGoogleSessionBindingSetting(t *testing.T) {
	const setting = "BROKER_GOOGLE_SESSION_SECRETS"
	const key = "projects/acme/locations/global/keyRings/sessions/cryptoKeys/federation/cryptoKeyVersions/1"
	e := validEnv()
	e["BROKER_KMS_APP_SECRETS"] = "APP_KEY=" + key
	cfg, err := Load(env(e))
	if err != nil || cfg.GoogleSessionSecrets != nil || cfg.KMSAppSecrets["APP_KEY"] != key {
		t.Fatalf("Load without %s: Google bindings %v, App bindings %v, err %v", setting, cfg.GoogleSessionSecrets, cfg.KMSAppSecrets, err)
	}
	e[setting] = " SESSION=" + key + "\tgoogle.session=" + key + "\n"
	cfg, err = Load(env(e))
	want := map[string]string{"SESSION": key, "google.session": key}
	if err != nil || !maps.Equal(cfg.GoogleSessionSecrets, want) || !maps.Equal(cfg.KMSAppSecrets, map[string]string{"APP_KEY": key}) {
		t.Fatalf("Load with %s: Google bindings %v, App bindings %v, err %v", setting, cfg.GoogleSessionSecrets, cfg.KMSAppSecrets, err)
	}
	for _, entry := range []string{"SESSION", "google.ses_sion=" + key, "OTHER=not-a-version", "SESSION=" + key} {
		e[setting] = "SESSION=" + key + " " + entry
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), strconv.Quote(entry)) {
			t.Errorf("Load with %q = %v, want refusal naming the setting and entry", entry, err)
		}
	}
}

func TestTheTailscaleBindingIsOnePairSetWithItsTokenFile(t *testing.T) {
	const (
		binding, file = "BROKER_TAILSCALE_FEDERATION_SECRET", "BROKER_TAILSCALE_TOKEN_FILE"
		secret        = "TAILNET_READ_TOKEN"
		client        = "exampleCNTRL-exampleCNTRL"
	)
	load := func(pair, tokenFile string) (Config, error) {
		e := validEnv()
		e[binding], e[file] = pair, tokenFile
		return Load(env(e))
	}
	if cfg, err := load("", ""); err != nil || cfg.TailscaleFederationSecret != (secrets.TailscaleBinding{}) || cfg.TailscaleTokenFile != "" {
		t.Fatalf("Load with neither setting = %+v, %q, %v; want no binding, no file and no refusal", cfg.TailscaleFederationSecret, cfg.TailscaleTokenFile, err)
	}
	for _, name := range []string{secret, "tailnet.read"} {
		cfg, err := load(" "+name+"="+client+"\n", "/run/tailscale/token")
		if want := (secrets.TailscaleBinding{Secret: name, ClientID: client}); err != nil || cfg.TailscaleFederationSecret != want {
			t.Fatalf("Load with %s = %+v, %v; want %+v", name, cfg.TailscaleFederationSecret, err, want)
		}
	}
	for _, alone := range []struct{ pair, file, missing string }{
		{secret + "=" + client, "", file},
		{"", "/run/tailscale/token", binding},
	} {
		if _, err := load(alone.pair, alone.file); err == nil || !strings.Contains(err.Error(), alone.missing+" is not") {
			t.Errorf("Load with %q and the token file %q = %v; want a refusal that names the missing %s", alone.pair, alone.file, err, alone.missing)
		}
	}
	const key = "tskey-client-" + "canary"
	for _, pair := range []string{
		secret,
		"=" + client,
		secret + "=",
		"agent-secrets-tailnet-read-token=" + client,
		secret + "=" + client + " OTHER_TOKEN=" + client,
		secret + "=" + client + "," + client,
		secret + "=" + key,
		key + "=" + secret,
		key,
	} {
		_, err := load(pair, "/run/tailscale/token")
		if err == nil || !strings.HasPrefix(err.Error(), binding+" ") || strings.Contains(err.Error(), key) {
			t.Errorf("Load with %q = %v; want a refusal that names the setting and quotes no key", pair, err)
		}
	}
}

func TestSlackChainKMSKeySetting(t *testing.T) {
	const setting = "BROKER_SLACK_CHAIN_KMS_KEY"
	const key = "projects/acme/locations/global/keyRings/agent-secrets/cryptoKeys/slack-login-chains"
	for _, input := range []string{"", key, "projects/x/keyRings/y", key + "/cryptoKeyVersions/1"} {
		e := validEnv()
		e[setting] = input
		cfg, err := Load(env(e))
		if input == "" || input == key {
			if err != nil || cfg.SlackChainKMSKey != input {
				t.Errorf("valid %s was not kept: %v", setting, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("invalid %s did not report the setting: %v", setting, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAppOperationsBindingsAreReadFromTheirSetting(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AppOperations != nil {
		t.Fatalf("AppOperations = %v, want nil when BROKER_GITHUB_APP_OPERATIONS is unset", cfg.AppOperations)
	}

	e := validEnv()
	e["BROKER_GITHUB_APP_OPERATIONS"] = " dispatch=WIDGETS_APP:123456\tlegion-daemond=github.widgets:123456\n"
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]appops.Binding{
		"dispatch":       {Source: "WIDGETS_APP", AppID: "123456"},
		"legion-daemond": {Source: "github.widgets", AppID: "123456"},
	}
	if !maps.Equal(cfg.AppOperations, want) {
		t.Fatalf("AppOperations = %v, want %v", cfg.AppOperations, want)
	}

	maps.Copy(e, map[string]string{
		"BROKER_K8S_OIDC_ISSUER":   "https://oidc.eks.example.invalid/id/EXAMPLE",
		"BROKER_K8S_OIDC_AUDIENCE": "agent-secrets",
		"BROKER_API_ACCOUNTS": "dispatch=system:serviceaccount:example-ns:example-dispatch " +
			"legion-daemond=system:serviceaccount:legion-acme:legion-daemon legion-daemond=system:serviceaccount:legion-widgets:legion-daemon",
		"BROKER_SERVICE_LOGINS": "legion-daemond=system:serviceaccount:legion-acme:legion-daemon legion-daemond=system:serviceaccount:legion-widgets:legion-daemon",
	})
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatalf("Load with two daemons' accounts calling as legion-daemond = %v; want it loaded", err)
	}
	daemons := 0
	for _, account := range cfg.APIAccounts {
		if account.Name == "legion-daemond" {
			daemons++
		}
	}
	if daemons != 2 {
		t.Fatalf("BROKER_API_ACCOUNTS loaded %d accounts calling as legion-daemond, want 2", daemons)
	}

	proof := maps.Clone(e)
	proof["BROKER_API_ACCOUNTS"] += " answer-loop-proof=system:serviceaccount:example-ns:example-answer-loop-proof"
	if _, err := Load(env(proof)); err == nil || !strings.HasPrefix(err.Error(), "BROKER_API_ACCOUNTS ") ||
		!strings.Contains(err.Error(), strconv.Quote("answer-loop-proof")) || !strings.Contains(err.Error(), "does not know") {
		t.Fatalf("Load with BROKER_API_ACCOUNTS naming answer-loop-proof = %v; want the refusal of a caller the broker does not know", err)
	}

	for _, row := range []struct{ entry, want string }{
		{"legion-daemond", "must be <caller>=<SECRET NAME>:<App id> entries"},
		{"legion-daemond=WIDGETS_APP", "must be <caller>=<SECRET NAME>:<App id> entries"},
		{"stranger=WIDGETS_APP:123456", "does not know"},
		{"listener=WIDGETS_APP:123456", "makes no App operation"},
		{"legion-daemond=widgets-app:123456", "not an agent secret name"},
		{"legion-daemond=WIDGETS_APP:12a456", "App id"},
		{"legion-daemond=WIDGETS_APP:", "App id"},
		{"dispatch=OTHER_APP:654321", "names the caller dispatch twice"},
	} {
		e := validEnv()
		e["BROKER_GITHUB_APP_OPERATIONS"] = "dispatch=WIDGETS_APP:123456 " + row.entry
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_GITHUB_APP_OPERATIONS ") ||
			!strings.Contains(err.Error(), row.want) || !strings.Contains(err.Error(), strconv.Quote(row.entry)) {
			t.Errorf("Load(BROKER_GITHUB_APP_OPERATIONS with %q) = %v, want a refusal naming the setting, the entry and %q", row.entry, err, row.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAppOperationsRepositoryScopesAreReadFromTheirSetting(t *testing.T) {
	const (
		acme    = "system:serviceaccount:legion-acme:legion-daemon"
		widgets = "system:serviceaccount:legion-widgets:legion-daemon"
	)
	e := validEnv()
	maps.Copy(e, map[string]string{
		"BROKER_K8S_OIDC_ISSUER":   "https://oidc.eks.example.invalid/id/EXAMPLE",
		"BROKER_K8S_OIDC_AUDIENCE": "agent-secrets",
		"BROKER_API_ACCOUNTS":      "legion-daemond=" + acme + " legion-daemond=" + widgets + " listener=system:serviceaccount:example-ns:example-listener",
	})
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	for account, entry := range cfg.APIAccounts {
		if entry.Repositories != nil {
			t.Fatalf("%s has repositories %v with BROKER_GITHUB_APP_REPOSITORIES unset, want none", account.Address, entry.Repositories)
		}
	}

	e["BROKER_GITHUB_APP_REPOSITORIES"] = acme + "=acme/widgets,acme/* \n" + widgets + "=widgets/api"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{acme: {"acme/widgets", "acme/*"}, widgets: {"widgets/api"}}
	for account, entry := range cfg.APIAccounts {
		if !slices.Equal(entry.Repositories, want[account.Address]) {
			t.Fatalf("%s has repositories %v, want %v", account.Address, entry.Repositories, want[account.Address])
		}
	}

	for _, row := range []struct{ entry, want string }{
		{acme, "must be <account>=<owner>/<repository>"},
		{"system:serviceaccount:legion-other:legion-daemon=other/api", "does not list"},
		{"system:serviceaccount:example-ns:example-listener=acme/api", "makes no App operation"},
		{widgets + "=widgets", "owner/name or owner/*"},
		{widgets + "=-widgets/api", "owner/name or owner/*"},
		{widgets + "=widgets/..", "owner/name or owner/*"},
		{widgets + "=*/api", "owner/name or owner/*"},
		{widgets + "=", "owner/name or owner/*"},
		{acme + "=acme/gadgets", "names the account " + acme + " twice"},
	} {
		e := maps.Clone(e)
		e["BROKER_GITHUB_APP_REPOSITORIES"] = acme + "=acme/widgets " + row.entry
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_GITHUB_APP_REPOSITORIES ") ||
			!strings.Contains(err.Error(), row.want) || !strings.Contains(err.Error(), strconv.Quote(row.entry)) {
			t.Errorf("Load(BROKER_GITHUB_APP_REPOSITORIES with %q) = %v, want a refusal naming the setting, the entry and %q", row.entry, err, row.want)
		}
	}
}

func TestLoadRefusesAURLWithoutPrintingItsCredential(t *testing.T) {
	for _, row := range []struct{ name, value, want string }{
		{"BROKER_PUBLIC_URL", userinfoURL("https", "tokuser9f3", "hunter2pw", "secrets.example/v1?token=qtok77"), redact.NotPrinted},
		{"BROKER_PUBLIC_URL", userinfoURL("https", "tokuser9f3", "hunter2pw%zz", "secrets.example"), redact.NotPrinted},
		{"BROKER_PUBLIC_URL", "https://secrets.example/v1", `"https://secrets.example/v1"`},
		{"BROKER_MACHINE_LOGIN_URL", userinfoURL("ftp", "tokuser9f3", "hunter2pw", "dispatch.example/x"), redact.NotPrinted},
	} {
		e := validEnv()
		e[row.name] = row.value
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), row.name) || !strings.Contains(err.Error(), row.want) {
			t.Errorf("Load(%s=%q) = %v, want a refusal naming it and %s", row.name, row.value, err, row.want)
			continue
		}
		for _, secret := range []string{"tokuser9f3", "hunter2pw", "qtok77"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("Load(%s=%q) = %v, names %q", row.name, row.value, err, secret)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesMaxGrantSeconds(t *testing.T) {
	e := validEnv()
	e["BROKER_MAX_GRANT_SECONDS"] = "3600"
	_, err := Load(env(e))
	if err == nil || !strings.HasPrefix(err.Error(), "BROKER_MAX_GRANT_SECONDS is removed; ") {
		t.Fatalf("Load(BROKER_MAX_GRANT_SECONDS set) = %v, want a refusal naming BROKER_MAX_GRANT_SECONDS", err)
	}
}

func TestLoadDefaultsTheIntegerSettings(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LeaseSeconds != 900 || cfg.ProofSkewSeconds != 60 || cfg.AccessTokenSeconds != 900 ||
		cfg.LauncherCredentialSeconds != 2592000 || cfg.SweepSeconds != 5 || cfg.DrainSeconds != 5 ||
		cfg.SessionCarrySeconds != 43200 {
		t.Fatalf("defaults wrong: LeaseSeconds=%d ProofSkewSeconds=%d AccessTokenSeconds=%d LauncherCredentialSeconds=%d SweepSeconds=%d DrainSeconds=%d SessionCarrySeconds=%d",
			cfg.LeaseSeconds, cfg.ProofSkewSeconds, cfg.AccessTokenSeconds, cfg.LauncherCredentialSeconds, cfg.SweepSeconds, cfg.DrainSeconds, cfg.SessionCarrySeconds)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheDrainSeconds(t *testing.T) {
	for _, good := range []struct {
		value string
		want  int
	}{{"0", 0}, {"30", 30}, {"120", 120}} {
		e := validEnv()
		e["BROKER_DRAIN_SECONDS"] = good.value
		cfg, err := Load(env(e))
		if err != nil || cfg.DrainSeconds != good.want {
			t.Fatalf("Load(BROKER_DRAIN_SECONDS=%s) = %d, %v; want %d", good.value, cfg.DrainSeconds, err, good.want)
		}
	}
	for _, bad := range []string{"121", "-1", "five", "5s", "5.0", " "} {
		e := validEnv()
		e["BROKER_DRAIN_SECONDS"] = bad
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_DRAIN_SECONDS must be a whole number between 0 and 120") {
			t.Fatalf("Load(BROKER_DRAIN_SECONDS=%q) = %v, want a refusal naming BROKER_DRAIN_SECONDS and its range", bad, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesALeaseAnOutageCanRunOut(t *testing.T) {
	model := leasetime.Production()
	for _, sweep := range []int{5, 60} {
		floor := int(model.Shortest(time.Duration(sweep)*time.Second) / time.Second)
		refused, accepted := strconv.Itoa(floor-1), strconv.Itoa(floor)
		e := validEnv()
		e["BROKER_LEASE_SECONDS"], e["BROKER_SWEEP_SECONDS"] = refused, strconv.Itoa(sweep)
		_, err := Load(env(e))
		if err == nil {
			t.Fatalf("Load(lease %s, sweep %d) accepted a lease an outage of %d sweeps can run out", refused, sweep, leasetime.NotServingSweeps)
		}
		for _, want := range []string{
			"BROKER_LEASE_SECONDS (" + refused + ")",
			"BROKER_SWEEP_SECONDS (" + strconv.Itoa(sweep) + ")",
			"a gap of " + strconv.Itoa(leasetime.NotServingSweeps*sweep) + " s",
			"the time its renewer then takes to renew",
			"The shortest lease that survives both renewers at this sweep is " + accepted + " s.",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Load(lease %s, sweep %d) = %q, want it to name %q", refused, sweep, err, want)
			}
		}
		t.Logf("lease %s at a sweep of %d is refused: %v", refused, sweep, err)
		e["BROKER_LEASE_SECONDS"] = accepted
		if cfg, err := Load(env(e)); err != nil || cfg.LeaseSeconds != floor || cfg.SweepSeconds != sweep {
			t.Fatalf("Load(lease %s, sweep %d) = lease %d sweep %d, %v; want the shortest lease that survives accepted", accepted, sweep, cfg.LeaseSeconds, cfg.SweepSeconds, err)
		}
		t.Logf("lease %s at a sweep of %d is accepted", accepted, sweep)
	}
	for _, c := range []struct{ lease, sweep string }{
		{"", ""},
		{"900", "60"},
	} {
		e := validEnv()
		if c.lease != "" {
			e["BROKER_LEASE_SECONDS"], e["BROKER_SWEEP_SECONDS"] = c.lease, c.sweep
		}
		cfg, err := Load(env(e))
		if err != nil {
			t.Errorf("Load(lease %q, sweep %q) = %v, want it accepted", c.lease, c.sweep, err)
			continue
		}
		t.Logf("lease %d at a sweep of %d is accepted", cfg.LeaseSeconds, cfg.SweepSeconds)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheTestSecond(t *testing.T) {
	if cfg, err := Load(env(validEnv())); err != nil || cfg.TestSecond != 0 || cfg.TimeUnit() != time.Second || cfg.LeaseSeconds != 900 {
		t.Fatalf("Load with BROKER_TEST_SECOND unset = (TestSecond %v, TimeUnit %v, LeaseSeconds %d, %v), want 0, 1s, 900, nil",
			cfg.TestSecond, cfg.TimeUnit(), cfg.LeaseSeconds, err)
	}

	e := validEnv()
	e["BROKER_LEASE_SECONDS"], e["BROKER_SWEEP_SECONDS"] = "30", "1"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_LEASE_SECONDS (30) is too short") || !strings.Contains(err.Error(), "91 s") {
		t.Fatalf("Load(BROKER_LEASE_SECONDS=30, BROKER_SWEEP_SECONDS=1) = %v, want production floor refusal naming 91 s", err)
	}

	e = validEnv()
	e["BROKER_TEST_SECOND"] = "50ms"
	e["BROKER_LEASE_SECONDS"], e["BROKER_SWEEP_SECONDS"] = "30", "1"
	if cfg, err := Load(env(e)); err != nil || cfg.TestSecond != 50*time.Millisecond || cfg.TimeUnit() != 50*time.Millisecond || cfg.LeaseSeconds != 30 || cfg.SweepSeconds != 1 {
		t.Fatalf("Load(BROKER_TEST_SECOND=50ms, 30/1) = (TestSecond %v, TimeUnit %v, lease %d, sweep %d, %v), want 50ms, 50ms, 30, 1, nil",
			cfg.TestSecond, cfg.TimeUnit(), cfg.LeaseSeconds, cfg.SweepSeconds, err)
	}

	e = validEnv()
	e["BROKER_TEST_SECOND"] = "50ms"
	e["BROKER_LEASE_SECONDS"], e["BROKER_SWEEP_SECONDS"] = "3", "1"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_LEASE_SECONDS") || !strings.Contains(err.Error(), "BROKER_SWEEP_SECONDS") {
		t.Fatalf("Load(BROKER_TEST_SECOND=50ms, 3/1) = %v, want refusal naming BROKER_LEASE_SECONDS and BROKER_SWEEP_SECONDS", err)
	}

	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"1ms", time.Millisecond},
		{"50ms", 50 * time.Millisecond},
		{"1s", time.Second},
		{" 50ms ", 50 * time.Millisecond},
	} {
		e := validEnv()
		e["BROKER_TEST_SECOND"] = tc.raw
		cfg, err := Load(env(e))
		if err != nil || cfg.TestSecond != tc.want || cfg.TimeUnit() != tc.want {
			t.Errorf("BROKER_TEST_SECOND=%q: got (TestSecond %v, TimeUnit %v, %v), want (%v, %v, nil)",
				tc.raw, cfg.TestSecond, cfg.TimeUnit(), err, tc.want, tc.want)
		}
	}

	for _, bad := range []string{" ", "\t", "0s", "999us", "1001ms", "2s", "-50ms", "fifty"} {
		e := validEnv()
		e["BROKER_TEST_SECOND"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_TEST_SECOND") || !strings.Contains(err.Error(), "1ms") || !strings.Contains(err.Error(), "1s") {
			t.Errorf("BROKER_TEST_SECOND=%q: err = %v, want refusal naming BROKER_TEST_SECOND, 1ms and 1s", bad, err)
		}
	}

	for _, val := range []string{"50ms", "1s"} {
		e := validEnv()
		e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
		e["BROKER_TEST_SECOND"] = val
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_TEST_SECOND") || !strings.Contains(err.Error(), "KUBERNETES_SERVICE_HOST") {
			t.Errorf("BROKER_TEST_SECOND=%q in cluster: err = %v, want refusal naming BROKER_TEST_SECOND and KUBERNETES_SERVICE_HOST", val, err)
		}
	}

	e = validEnv()
	e["BROKER_LEASE_TEST_SECONDS"] = "30"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_LEASE_TEST_SECONDS") || !strings.Contains(err.Error(), "removed") || !strings.Contains(err.Error(), "BROKER_TEST_SECOND") {
		t.Fatalf("Load(BROKER_LEASE_TEST_SECONDS=30) = %v, want removed refusal naming BROKER_LEASE_TEST_SECONDS and BROKER_TEST_SECOND", err)
	}
}

func TestLoadReadsTheTestGiveUp(t *testing.T) {
	t.Parallel()
	if cfg, err := Load(env(validEnv())); err != nil || !cfg.TestGiveUp.IsZero() {
		t.Fatalf("Load with BROKER_TEST_GIVE_UP unset = (TestGiveUp %q, %v), want the zero deadline and nil", cfg.TestGiveUp, err)
	}
	for _, raw := range []string{"2026-12-23T12:00:00Z", "none"} {
		e := validEnv()
		e["BROKER_TEST_GIVE_UP"] = raw
		if cfg, err := Load(env(e)); err != nil || cfg.TestGiveUp.String() != raw {
			t.Errorf("BROKER_TEST_GIVE_UP=%q: got (TestGiveUp %q, %v), want (%q, nil)", raw, cfg.TestGiveUp, err, raw)
		}
	}
	for _, bad := range []string{" ", "tomorrow", "12s", "2026-12-23 12:00:00"} {
		e := validEnv()
		e["BROKER_TEST_GIVE_UP"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_TEST_GIVE_UP") {
			t.Errorf("BROKER_TEST_GIVE_UP=%q: err = %v, want a refusal naming BROKER_TEST_GIVE_UP", bad, err)
		}
	}
	for _, raw := range []string{"2026-12-23T12:00:00Z", "none"} {
		e := validEnv()
		e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
		e["BROKER_TEST_GIVE_UP"] = raw
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_TEST_GIVE_UP") || !strings.Contains(err.Error(), "KUBERNETES_SERVICE_HOST") {
			t.Errorf("BROKER_TEST_GIVE_UP=%q in a cluster: err = %v, want a refusal naming BROKER_TEST_GIVE_UP and KUBERNETES_SERVICE_HOST", raw, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheProjectAccessTestFailureTTL(t *testing.T) {
	withProjectAccess := func() map[string]string {
		e := validEnv()
		e["BROKER_PROJECT_ACCESS_URL"] = "http://127.0.0.1:18084"
		e["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/run/stack/token"
		return e
	}

	if cfg, err := Load(env(validEnv())); err != nil || cfg.ProjectAccessTestFailureTTL != 0 {
		t.Fatalf("Load with BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL unset = (%v, %v), want 0, nil", cfg.ProjectAccessTestFailureTTL, err)
	}

	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"1ms", time.Millisecond},
		{"50ms", 50 * time.Millisecond},
		{"2s", 2 * time.Second},
		{" 50ms ", 50 * time.Millisecond},
	} {
		e := withProjectAccess()
		e["BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL"] = tc.raw
		cfg, err := Load(env(e))
		if err != nil || cfg.ProjectAccessTestFailureTTL != tc.want {
			t.Errorf("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=%q: got (%v, %v), want (%v, nil)",
				tc.raw, cfg.ProjectAccessTestFailureTTL, err, tc.want)
		}
	}

	for _, bad := range []string{" ", "\t", "0s", "999us", "2001ms", "3s", "-50ms", "fifty"} {
		e := withProjectAccess()
		e["BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL") || !strings.Contains(err.Error(), "1ms") || !strings.Contains(err.Error(), "2s") {
			t.Errorf("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=%q: err = %v, want refusal naming BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL, 1ms and 2s", bad, err)
		}
	}

	e := validEnv()
	e["BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL"] = "50ms"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL") || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_URL") {
		t.Fatalf("Load(BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms without URL) = %v, want refusal naming both variables", err)
	}

	for _, val := range []string{"50ms", "2s"} {
		e := withProjectAccess()
		e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
		e["BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL"] = val
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL") || !strings.Contains(err.Error(), "KUBERNETES_SERVICE_HOST") {
			t.Errorf("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=%q in cluster: err = %v, want refusal naming both variables", val, err)
		}
	}
}

func TestLoadReadsTrustedProxyHeaderOptionally(t *testing.T) {
	base := validEnv()
	cfg, err := Load(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TrustedProxyHeader != "" {
		t.Fatalf("TrustedProxyHeader = %q, want empty when BROKER_TRUSTED_PROXY_HEADER is unset", cfg.TrustedProxyHeader)
	}

	withHeader := validEnv()
	withHeader["BROKER_TRUSTED_PROXY_HEADER"] = "X-Forwarded-For"
	cfg, err = Load(env(withHeader))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TrustedProxyHeader != "X-Forwarded-For" {
		t.Fatalf("TrustedProxyHeader = %q, want X-Forwarded-For", cfg.TrustedProxyHeader)
	}
}

func TestLoadReadsTheProfilesFileOptionally(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProfilesFile != "" {
		t.Fatalf("ProfilesFile = %q, want empty when BROKER_PROFILES_FILE is unset", cfg.ProfilesFile)
	}

	e := airlockEnv()
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProfilesFile != "/etc/broker/profiles.json" {
		t.Fatalf("ProfilesFile = %q, want /etc/broker/profiles.json", cfg.ProfilesFile)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesTheAirlockRulesFileSetting(t *testing.T) {
	for name, e := range map[string]map[string]string{"alone": validEnv(), "beside BROKER_PROFILES_FILE": airlockEnv()} {
		e["BROKER_AIRLOCK_RULES_FILE"] = "/etc/broker/airlock.json"
		_, err := Load(env(e))
		if err == nil || err.Error() != "BROKER_AIRLOCK_RULES_FILE is removed; replaced by BROKER_PROFILES_FILE" {
			t.Errorf("Load with BROKER_AIRLOCK_RULES_FILE set %s = %v; want it refused, naming BROKER_PROFILES_FILE", name, err)
		}
	}
}

func airlockEnv() map[string]string {
	e := validEnv()
	e["BROKER_PROFILES_FILE"] = "/etc/broker/profiles.json"
	e["BROKER_AIRLOCK_PROXY_URL"] = "http://broker.legion.svc:13381"
	e["BROKER_AIRLOCK_CA_CERT_FILE"] = "/etc/broker/airlock-ca/tls.crt"
	e["BROKER_AIRLOCK_CA_KEY_FILE"] = "/etc/broker/airlock-ca/tls.key"
	return e
}

const subjectsFile = `{"kinds": [` +
	`{"name": "github", "hosts": ["api.github.com"], "ways": ["swap", "mint"]}, ` +
	`{"name": "slack", "hosts": ["slack.com"], "ways": ["swap"]}], ` +
	`"profiles": [` +
	`{"name": "GITHUB_READ", "source": "GITHUB_PAT", "proxy": "github"}, ` +
	`{"name": "TEST_MINTED_TOKEN", "proxy": {"hosts": ["dispatch.test"], "headers": ["Authorization"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/"}]}}, ` +
	`{"name": "APPROVE_TOKEN", "proxy": {"hosts": ["approve.test"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/approve/"}]}}]}`

func fileRules(t *testing.T, file string) proxyrules.Rules {
	t.Helper()
	profiles, err := policy.ParseProfiles([]byte(file))
	if err != nil {
		t.Fatalf("ParseProfiles: %v", err)
	}
	return profiles.FileRules()
}

// If this test fails because it is brittle, delete it.
func TestTheAirlocksProxySettingsAreRequiredForAKindOrADPoPBlock(t *testing.T) {
	proxied := AirlockSubjects(fileRules(t, subjectsFile))
	cfg, err := Load(env(airlockEnv()))
	if err != nil {
		t.Fatalf("Load with the airlock fully configured: %v", err)
	}
	if err := cfg.RequireAirlock(proxied); err != nil {
		t.Fatalf("RequireAirlock with the airlock fully configured: %v", err)
	}
	for _, missing := range []string{"BROKER_AIRLOCK_PROXY_URL", "BROKER_AIRLOCK_CA_CERT_FILE", "BROKER_AIRLOCK_CA_KEY_FILE"} {
		e := airlockEnv()
		delete(e, missing)
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load without %s = %v; want it taken, since a profiles file need not declare a kind", missing, err)
		}
		err = cfg.RequireAirlock(proxied)
		const declares = "BROKER_PROFILES_FILE declares kind github, kind slack, dpop block TEST_MINTED_TOKEN, dpop block APPROVE_TOKEN, so the broker runs the airlock's proxy for them"
		if err == nil || !strings.Contains(err.Error(), declares) || !strings.Contains(err.Error(), "missing "+missing) {
			t.Errorf("RequireAirlock without %s = %v; want a refusal that says %q and names the missing setting", missing, err, declares)
		}
	}

	e := validEnv()
	e["BROKER_PROFILES_FILE"] = "/etc/broker/profiles.json"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatalf("Load with a profiles file and none of the proxy's settings: %v", err)
	}
	if err := cfg.RequireAirlock(nil); err != nil {
		t.Fatalf("RequireAirlock of a file of no kind and no dpop block, with none of the proxy's settings: %v; want nil", err)
	}

	e = validEnv()
	e["BROKER_AIRLOCK_LISTEN_ADDR"] = "127.0.0.1:13999"
	e["BROKER_AIRLOCK_IDLE_SECONDS"] = "60"
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatalf("Load with no profiles file: %v", err)
	}
	if cfg.AirlockProxyURL != "" || cfg.AirlockCACertFile != "" || cfg.AirlockCAKeyFile != "" {
		t.Errorf("with no profiles file the proxy settings read %q, %q, %q; want none", cfg.AirlockProxyURL, cfg.AirlockCACertFile, cfg.AirlockCAKeyFile)
	}
	if cfg.AirlockListenAddr != "127.0.0.1:13999" || cfg.AirlockIdleSeconds != 60 {
		t.Errorf("airlock listen addr = %q and idle = %d; want 127.0.0.1:13999 and 60", cfg.AirlockListenAddr, cfg.AirlockIdleSeconds)
	}

	if cfg, err = Load(env(validEnv())); err != nil {
		t.Fatal(err)
	}
	if cfg.AirlockListenAddr != "127.0.0.1:13381" || cfg.AirlockIdleSeconds != 300 {
		t.Errorf("default airlock listen addr = %q and idle = %d; want 127.0.0.1:13381 and 300", cfg.AirlockListenAddr, cfg.AirlockIdleSeconds)
	}
}

// If this test fails because it is brittle, delete it.
func TestAirlockSubjectsNamesEachKindAndEachDPoPBlock(t *testing.T) {
	e := validEnv()
	e["BROKER_PROFILES_FILE"] = "/etc/broker/profiles.json"
	bare, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load with a profiles file and none of the proxy's settings: %v", err)
	}
	for _, c := range []struct {
		name, file string
		want       []string
	}{
		{"kinds, a profile behind one and dpop blocks", subjectsFile, []string{"kind github", "kind slack", "dpop block TEST_MINTED_TOKEN", "dpop block APPROVE_TOKEN"}},
		{"a kind no profile names", `{"kinds": [{"name": "example", "hosts": ["api.example.com"], "ways": ["swap"]}], "profiles": []}`, []string{"kind example"}},
		{"a dpop block alone", `{"profiles": [{"name": "APPROVE_TOKEN", "proxy": {"hosts": ["approve.test"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/approve/"}]}}]}`, []string{"dpop block APPROVE_TOKEN"}},
		{"a GitHub App's profile alone", `{"profiles": [{"name": "APP_KEY", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}]}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := AirlockSubjects(fileRules(t, c.file))
			if !slices.Equal(got, c.want) {
				t.Fatalf("AirlockSubjects = %q; want %q", got, c.want)
			}
			err := bare.RequireAirlock(got)
			if c.want == nil && err != nil {
				t.Fatalf("RequireAirlock of a file of neither kinds nor dpop blocks, with none of the proxy's settings: %v; want nil", err)
			}
			if c.want != nil && (err == nil || !strings.Contains(err.Error(), "declares "+strings.Join(c.want, ", ")+",")) {
				t.Fatalf("RequireAirlock with none of the proxy's settings = %v; want a refusal naming %q", err, c.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestMintedEntryRulesReadsTheFilesDPoPBlocksAndKinds(t *testing.T) {
	if err := MintedEntryRules(fileRules(t, subjectsFile)); err != nil {
		t.Fatalf("MintedEntryRules of a file whose kinds bind no dpop block's host: %v", err)
	}
	const block = `{"name": "TEST_MINTED_TOKEN", "proxy": {"hosts": ["dispatch.test"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/"}]}}`
	for _, host := range []string{"dispatch.test", "*.test"} {
		file := `{"kinds": [{"name": "dispatch", "hosts": ["api.example.com", "` + host + `"], "ways": ["swap"]}], "profiles": [` + block + `]}`
		err := MintedEntryRules(fileRules(t, file))
		if err == nil || !strings.Contains(err.Error(), "the kind dispatch") || !strings.Contains(err.Error(), "binds dispatch.test") || !strings.Contains(err.Error(), "TEST_MINTED_TOKEN") {
			t.Errorf("MintedEntryRules of a file whose kind binds %s = %v; want a refusal naming the kind dispatch, the host dispatch.test and TEST_MINTED_TOKEN", host, err)
		}
	}
}

func TestLoadReadsTheMetricsListenAddr(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MetricsListenAddr != "127.0.0.1:13382" {
		t.Errorf("default metrics listen addr = %q; want 127.0.0.1:13382", cfg.MetricsListenAddr)
	}
	for _, e := range []map[string]string{validEnv(), airlockEnv()} {
		e["BROKER_METRICS_LISTEN_ADDR"] = "0.0.0.0:13382"
		if cfg, err = Load(env(e)); err != nil {
			t.Fatal(err)
		}
		if cfg.MetricsListenAddr != "0.0.0.0:13382" {
			t.Errorf("metrics listen addr = %q; want 0.0.0.0:13382 as BROKER_METRICS_LISTEN_ADDR names it", cfg.MetricsListenAddr)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheAirlocksProxyURLIsHeldToItsForm(t *testing.T) {
	for _, row := range []struct{ name, value string }{
		{"a host and a port with no scheme", "proxy:13381"},
		{"a host with no scheme at all", "broker.legion.svc"},
		{"an authority with no scheme", "//broker.legion.svc:13381"},
		{"a scheme that is not http", "socks5://broker.legion.svc:13381"},
		{"a scheme and no host", "http://"},
		{"a path alone", "/airlock"},
		{"no URL at all", "http://%zz"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := airlockEnv()
			e["BROKER_AIRLOCK_PROXY_URL"] = row.value
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), "BROKER_AIRLOCK_PROXY_URL") {
				t.Errorf("Load(BROKER_AIRLOCK_PROXY_URL=%q) = %v; want a refusal naming the variable", row.value, err)
			}
		})
	}
	for _, value := range []string{"http://broker.legion.svc:13381", "https://airlock.example.com"} {
		e := airlockEnv()
		e["BROKER_AIRLOCK_PROXY_URL"] = value
		cfg, err := Load(env(e))
		if err != nil || cfg.AirlockProxyURL != value {
			t.Errorf("Load(BROKER_AIRLOCK_PROXY_URL=%q) = (%q, %v); want it taken as it is", value, cfg.AirlockProxyURL, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheAirlockClusterRanges(t *testing.T) {
	for _, row := range []struct{ name, value, want string }{
		{"unset", "", ""},
		{"one range", "34.118.224.0/20", "34.118.224.0/20"},
		{"IPv4 and IPv6 with spaces around the commas", " 34.118.224.0/20 , 2001:db8:5::/48,198.51.100.0/24 ", "34.118.224.0/20 2001:db8:5::/48 198.51.100.0/24"},
		{"a prefix with host bits, read as its network", "34.118.230.7/20", "34.118.224.0/20"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_AIRLOCK_CLUSTER_RANGES"] = row.value
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatalf("Load(BROKER_AIRLOCK_CLUSTER_RANGES=%q): %v", row.value, err)
			}
			var got []string
			for _, prefix := range cfg.AirlockClusterRanges {
				got = append(got, prefix.String())
			}
			if strings.Join(got, " ") != row.want {
				t.Fatalf("Load(BROKER_AIRLOCK_CLUSTER_RANGES=%q) read %q; want %q", row.value, got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAClusterRangeItCannotRead(t *testing.T) {
	for _, row := range []struct{ name, value, want string }{
		{"a trailing comma", "34.118.224.0/20,", "element 2 is empty"},
		{"a leading comma", ",34.118.224.0/20", "element 1 is empty"},
		{"a blank element between two", "34.118.224.0/20, ,198.51.100.0/24", "element 2 is empty"},
		{"an element that is no prefix", "34.118.224.0/20,not-a-range", "element 2 is not a CIDR prefix"},
		{"an address with no prefix length", "34.118.224.1", "element 1 is not a CIDR prefix"},
		{"an IPv4-mapped IPv6 prefix", "::ffff:34.118.224.0/116", "element 1 is an IPv4-mapped IPv6 prefix"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, e := range []map[string]string{validEnv(), airlockEnv()} {
				e["BROKER_AIRLOCK_CLUSTER_RANGES"] = row.value
				_, err := Load(env(e))
				if err == nil || !strings.Contains(err.Error(), "BROKER_AIRLOCK_CLUSTER_RANGES") || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("Load(BROKER_AIRLOCK_CLUSTER_RANGES=%q) = %v; want a refusal naming the setting and %q", row.value, err, row.want)
				}
				if strings.Contains(err.Error(), "not-a-range") {
					t.Fatalf("the refusal quotes the element: %v", err)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheClusterRangesMustHoldTheKubernetesServiceAddress(t *testing.T) {
	requireAirlock := func(t *testing.T, e map[string]string, proxied []string) error {
		t.Helper()
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load(KUBERNETES_SERVICE_HOST=%q, BROKER_AIRLOCK_CLUSTER_RANGES=%q): %v; want it taken, since the ranges are required by the profiles the boot reads", e["KUBERNETES_SERVICE_HOST"], e["BROKER_AIRLOCK_CLUSTER_RANGES"], err)
		}
		return cfg.RequireAirlock(proxied)
	}
	proxied := []string{"kind example"}
	for _, row := range []struct{ name, host, ranges, want string }{
		{"the setting missing", "34.118.224.1", "", "BROKER_AIRLOCK_CLUSTER_RANGES is required"},
		{"a KUBERNETES_SERVICE_HOST that is not an address", "kubernetes.default.svc", "34.118.224.0/20", "KUBERNETES_SERVICE_HOST is not an IP address"},
		{"a range that does not hold the address", "34.118.224.1", "198.51.100.0/24", "KUBERNETES_SERVICE_HOST 34.118.224.1 is inside no range"},
		{"an IPv6 address outside an IPv4 range", "2001:db8:5::1", "34.118.224.0/20", "KUBERNETES_SERVICE_HOST 2001:db8:5::1 is inside no range"},
		{"a KUBERNETES_SERVICE_HOST of spaces", "   ", "", "BROKER_AIRLOCK_CLUSTER_RANGES is required"},
		{"a KUBERNETES_SERVICE_HOST of a tab", "\t", "", "BROKER_AIRLOCK_CLUSTER_RANGES is required"},
		{"a zoned address outside the ranges", "fe80::1%some arbitrary text", "34.118.224.0/20", "KUBERNETES_SERVICE_HOST fe80::1 is inside no range"},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) {
			e := airlockEnv()
			e["KUBERNETES_SERVICE_HOST"] = row.host
			e["BROKER_AIRLOCK_CLUSTER_RANGES"] = row.ranges
			err := requireAirlock(t, e, proxied)
			if err == nil {
				t.Fatalf("RequireAirlock(KUBERNETES_SERVICE_HOST=%q, BROKER_AIRLOCK_CLUSTER_RANGES=%q) = nil; want a refusal", row.host, row.ranges)
			}
			for _, want := range []string{"BROKER_AIRLOCK_CLUSTER_RANGES", "KUBERNETES_SERVICE_HOST", row.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal reads %q; want it to name %q", err, want)
				}
			}
			if row.host == "kubernetes.default.svc" && strings.Contains(err.Error(), row.host) {
				t.Errorf("the refusal quotes a KUBERNETES_SERVICE_HOST that is not an address: %v", err)
			}
			if strings.Contains(err.Error(), "arbitrary") {
				t.Errorf("the refusal repeats the text after a zone's %%: %v", err)
			}
		})
	}
	for _, row := range []struct{ name, host, ranges string }{
		{"a range that holds the address", "34.118.224.1", "34.118.224.0/20"},
		{"a later range that holds the address", "34.118.224.1", "198.51.100.0/24, 34.118.224.0/20"},
		{"an IPv6 range that holds an IPv6 address", "2001:db8:5::1", "2001:db8:5::/48"},
		{"an IPv6 range that holds a zoned IPv6 address", "2001:db8:5::1%eth0", "2001:db8:5::/48"},
		{"outside a cluster, with the setting missing", "", ""},
		{"outside a cluster, with a range", "", "34.118.224.0/20"},
	} {
		t.Run("starts with "+row.name, func(t *testing.T) {
			e := airlockEnv()
			e["KUBERNETES_SERVICE_HOST"] = row.host
			e["BROKER_AIRLOCK_CLUSTER_RANGES"] = row.ranges
			if err := requireAirlock(t, e, proxied); err != nil {
				t.Fatalf("RequireAirlock(KUBERNETES_SERVICE_HOST=%q, BROKER_AIRLOCK_CLUSTER_RANGES=%q): %v", row.host, row.ranges, err)
			}
		})
	}
	t.Run("starts in a cluster with no airlock and no ranges", func(t *testing.T) {
		e := validEnv()
		e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
		if err := requireAirlock(t, e, nil); err != nil {
			t.Fatalf("RequireAirlock with no profiles file in a cluster: %v", err)
		}
	})
	t.Run("starts in a cluster with a profiles file of no kind and no dpop block, and no ranges", func(t *testing.T) {
		e := airlockEnv()
		e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
		if err := requireAirlock(t, e, nil); err != nil {
			t.Fatalf("RequireAirlock of a file of no kind and no dpop block in a cluster: %v", err)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestEveryAddressConfigReadsIsReadWithoutItsZone(t *testing.T) {
	e := validEnv()
	e["BROKER_AIRLOCK_TEST_RESOLVE"] = "s.airlock.test=2001:db8::1%eth0 t.airlock.test=::ffff:127.0.0.2"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load with a zoned and a mapped BROKER_AIRLOCK_TEST_RESOLVE address: %v", err)
	}
	for host, want := range map[string]netip.Addr{
		"s.airlock.test": netip.MustParseAddr("2001:db8::1"),
		"t.airlock.test": netip.MustParseAddr("127.0.0.2"),
	} {
		if got := cfg.AirlockTestResolve[host]; got != want {
			t.Errorf("BROKER_AIRLOCK_TEST_RESOLVE read %s as %v; want %v, with no zone and unmapped", host, got, want)
		}
	}
	for _, issuer := range []string{"http://[::1%25lo]:8080", "http://[::1]:8080", "http://127.0.0.1:8080"} {
		if !signInIssuerOK(issuer) {
			t.Errorf("signInIssuerOK(%q) = false; want true: it is a loopback address", issuer)
		}
	}
	for _, issuer := range []string{"http://[2001:db8::1%25lo]:8080", "http://[fe80::1%25eth0]:8080", "http://example.com"} {
		if signInIssuerOK(issuer) {
			t.Errorf("signInIssuerOK(%q) = true; want false: it is no loopback address", issuer)
		}
	}
	e = validEnv()
	e["BROKER_AIRLOCK_CLUSTER_RANGES"] = "2001:db8:5::%eth0/48"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "element 1 is not a CIDR prefix") {
		t.Fatalf("Load(a zoned prefix) = %v; want the refusal naming element 1", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPrivateUpstreamEntryIsRefusedUnlessItIsOne(t *testing.T) {
	const setting = "BROKER_PROXY_PRIVATE_UPSTREAM"
	if cfg, err := Load(env(airlockEnv())); err != nil || cfg.ProxyPrivateUpstreams != nil {
		t.Fatalf("Load with %s unset = %+v, %v; want none", setting, cfg.ProxyPrivateUpstreams, err)
	}
	for _, row := range []struct{ value, dialAllow, ranges, wantURL string }{
		{"dispatch.test=http://dispatch.dispatch.svc.cluster.local:8766", "", "", "http://dispatch.dispatch.svc.cluster.local:8766"},
		{" dispatch.test=https://10.0.0.5/ ", "", "", "https://10.0.0.5/"},
		{"dispatch.test=http://10.0.0.5:8766", "", "", "http://10.0.0.5:8766"},
		{"dispatch.test=http://[fd12:3456::5]:8766", "", "", "http://[fd12:3456::5]:8766"},
		{"dispatch.test=http://100.64.1.1:8766", "", "", "http://100.64.1.1:8766"},
		{"dispatch.test=http://34.118.224.10:8766", "", "34.118.224.0/20", "http://34.118.224.10:8766"},
		{"dispatch.test=http://127.0.0.1:8766", "127.0.0.1:8766", "", "http://127.0.0.1:8766"},
		{"dispatch.test=http://localhost", "localhost:80", "", "http://localhost"},
	} {
		e := airlockEnv()
		e[setting] = row.value
		if row.dialAllow != "" {
			e["BROKER_AIRLOCK_TEST_DIAL_ALLOW"] = row.dialAllow
		}
		e["BROKER_AIRLOCK_CLUSTER_RANGES"] = row.ranges
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load(%s=%q, BROKER_AIRLOCK_TEST_DIAL_ALLOW=%q, BROKER_AIRLOCK_CLUSTER_RANGES=%q): %v", setting, row.value, row.dialAllow, row.ranges, err)
		}
		if got := cfg.ProxyPrivateUpstreams; len(got) != 1 || got[0].Host != "dispatch.test" || got[0].URL == nil || got[0].URL.String() != row.wantURL {
			t.Fatalf("Load(%s=%q) read %+v; want the host dispatch.test and the URL %s", setting, row.value, got, row.wantURL)
		}
	}
	const userWord = "secret-word"
	for _, row := range []struct{ name, value, dialAllow, want string }{
		{"an entry with no =", "dispatch.test", "", "must be <host>=<url> entries"},
		{"an entry with no URL", "dispatch.test=", "", "must be <host>=<url> entries"},
		{"a host that is a pattern", "*.test=http://10.0.0.5:8766", "", "in lower case, with no"},
		{"a host with a capital letter", "Dispatch.test=http://10.0.0.5:8766", "", "in lower case, with no"},
		{"a URL that does not parse", "dispatch.test=http://u:" + userWord + "@[10.0.0.5", "", "does not parse"},
		{"an ftp URL", "dispatch.test=ftp://10.0.0.5:21/" + userWord, "", "must be http or https"},
		{"a URL with no host", "dispatch.test=http://:8766/" + userWord, "", "names no host"},
		{"a URL with port 0", "dispatch.test=http://10.0.0.5:0/" + userWord, "", "port outside 1 to 65535"},
		{"a URL with port 65536", "dispatch.test=http://10.0.0.5:65536", "", "port outside 1 to 65535"},
		{"a URL with a user", "dispatch.test=http://u:" + userWord + "@10.0.0.5:8766", "", "carries a user"},
		{"a URL with a path", "dispatch.test=http://10.0.0.5:8766/" + userWord, "", "has a path"},
		{"a loopback URL with a path", "dispatch.test=http://127.0.0.1:8766/" + userWord, "", "has a path"},
		{"a URL with a query", "dispatch.test=http://10.0.0.5:8766?q=" + userWord, "", "has a query"},
		{"a URL with a fragment", "dispatch.test=http://10.0.0.5:8766#" + userWord, "", "has a fragment"},
		{"a URL with an empty fragment", "dispatch.test=http://10.0.0.5:8766#", "", "has a fragment"},
		{"a URL with no <host>=, a user and a query", "http://u:" + userWord + "@10.0.0.5:8766/?a=b", "", "holds a URL's scheme, user or path"},
		{"a URL with no <host>= and no scheme, a user and a query", "u:" + userWord + "@10.0.0.5:8766/?a=b", "", "holds a URL's scheme, user or path"},
		{"a URL with no <host>=, a path and a query", "10.0.0.5:8766/" + userWord + "?a=b", "", "holds a URL's scheme, user or path"},
		{"localhost", "dispatch.test=http://localhost:8766", "", "resolves to loopback"},
		{"localhost with the root's trailing dot", "dispatch.test=http://localhost.:8766", "", "resolves to loopback"},
		{"a name under .localhost", "dispatch.test=http://dispatch.localhost:8766", "", "resolves to loopback"},
		{"a name under .localhost with the root's trailing dot", "dispatch.test=http://dispatch.localhost.:8766", "", "resolves to loopback"},
		{"a public address", "dispatch.test=http://8.8.8.8:8766", "", "which this proxy would also tunnel to"},
		{"a documentation address, which the proxy reads as public", "dispatch.test=http://203.0.113.5:8766", "", "which this proxy would also tunnel to"},
		{"a public IPv6 address", "dispatch.test=http://[2001:4860:4860::8888]:8766", "", "which this proxy would also tunnel to"},
		{"a loopback address", "dispatch.test=http://127.0.0.1:8766", "", "a loopback or link-local address"},
		{"a loopback IPv6 address", "dispatch.test=http://[::1]:8766", "", "a loopback or link-local address"},
		{"the IPv4 metadata server", "dispatch.test=http://169.254.169.254", "", "a loopback or link-local address"},
		{"an unspecified address", "dispatch.test=http://0.0.0.0:8766", "", "an unspecified or multicast address"},
		{"the IPv4 broadcast address", "dispatch.test=http://255.255.255.255:8766", "", "the IPv4 broadcast address"},
		{"Google's IPv6 metadata server", "dispatch.test=http://[fd20:ce::254]", "", "a cloud metadata server's address"},
		{"Amazon's IPv6 metadata server", "dispatch.test=http://[fd00:ec2::254]", "", "a cloud metadata server's address"},
		{"an address of 0.0.0.0/8", "dispatch.test=http://0.0.0.1:8766", "", "an address of 0.0.0.0/8"},
		{"the NAT64 form of the IPv4 metadata server", "dispatch.test=http://[64:ff9b::a9fe:a9fe]", "", "carries an IPv4 address"},
		{"the NAT64 form of a loopback address", "dispatch.test=http://[64:ff9b::7f00:1]:8766", "", "carries an IPv4 address"},
		{"the NAT64 form of a private address", "dispatch.test=http://[64:ff9b::a00:5]:8766", "", "carries an IPv4 address"},
		{"the 6to4 form of the IPv4 metadata server", "dispatch.test=http://[2002:a9fe:a9fe::1]", "", "carries an IPv4 address"},
		{"the IPv4-compatible form of a loopback address", "dispatch.test=http://[::7f00:1]:8766", "", "carries an IPv4 address"},
		{"a Teredo address whose server is the IPv4 metadata server", "dispatch.test=http://[2001:0:a9fe:a9fe::1]", "", "carries an IPv4 address"},
		{"an address of the local-use translation prefix", "dispatch.test=http://[64:ff9b:1::a9fe:a9fe]", "", "a local-use translation IPv6 address"},
		{"a loopback address the dial allow names on another port", "dispatch.test=http://127.0.0.1:8766", "127.0.0.1:8767", "a loopback or link-local address"},
	} {
		e := airlockEnv()
		e[setting] = row.value
		if row.dialAllow != "" {
			e["BROKER_AIRLOCK_TEST_DIAL_ALLOW"] = row.dialAllow
		}
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: Load(%s=%q) = %v; want a refusal naming the setting and %q", row.name, setting, row.value, err, row.want)
			continue
		}
		if strings.Contains(err.Error(), userWord) {
			t.Errorf("%s: the refusal quotes a part of the URL a credential can sit in: %v", row.name, err)
		}
	}
	e := validEnv()
	e[setting] = "dispatch.test=http://10.0.0.5:8766"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "needs BROKER_PROFILES_FILE") {
		t.Errorf("Load(%s with no profiles file) = %v; want a refusal naming the setting and BROKER_PROFILES_FILE", setting, err)
	}
	ranged := airlockEnv()
	ranged["BROKER_AIRLOCK_CLUSTER_RANGES"] = "34.118.224.0/20"
	ranged[setting] = "dispatch.test=http://34.118.240.1:8766"
	if _, err := Load(env(ranged)); err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "which this proxy would also tunnel to: list its range in BROKER_AIRLOCK_CLUSTER_RANGES") {
		t.Errorf("Load(%s=%q, BROKER_AIRLOCK_CLUSTER_RANGES=34.118.224.0/20) = %v; want a refusal naming the setting and the address the proxy would tunnel to", setting, ranged[setting], err)
	}
	carried := airlockEnv()
	carried["BROKER_AIRLOCK_CLUSTER_RANGES"] = "64:ff9b::/96"
	carried[setting] = "dispatch.test=http://[64:ff9b::a9fe:a9fe]"
	if _, err := Load(env(carried)); err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "carries an IPv4 address") {
		t.Errorf("Load(%s=%q, BROKER_AIRLOCK_CLUSTER_RANGES=64:ff9b::/96) = %v; want a refusal naming the setting and the form", setting, carried[setting], err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCheckOfADestinationsAddressIsTheStartsRule(t *testing.T) {
	const setting = "BROKER_PROXY_PRIVATE_UPSTREAM"
	everything := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}
	for _, url := range []string{
		"http://127.0.0.1:8766", "http://[::1]:8766", "http://localhost:8766", "http://dispatch.localhost.:8766",
		"http://169.254.169.254", "http://[fe80::1]", "http://[fd20:ce::254]", "http://[fd00:ec2::254]",
		"http://255.255.255.255:8766", "http://0.0.0.0:8766", "http://0.0.0.1:8766", "http://224.0.0.1",
		"http://[64:ff9b::a9fe:a9fe]", "http://[2002:a9fe:a9fe::1]", "http://[::7f00:1]:8766", "http://[2001:0:a9fe:a9fe::1]",
		"http://[64:ff9b:1::a9fe:a9fe]", "http://[64:ff9b::a00:5]:8766",
		"http://8.8.8.8:8766", "http://203.0.113.5:8766", "http://34.118.224.10:8766", "http://34.118.240.1:8766", "http://[2001:4860:4860::8888]",
		"http://10.0.0.5:8766", "https://10.0.0.5", "http://100.64.1.1:8766", "http://[fd12:3456::5]:8766",
		"http://dispatch.dispatch.svc.cluster.local:8766",
	} {
		upstreams, err := ParsePrivateUpstreams("dispatch.test=" + url)
		if err != nil || len(upstreams) != 1 {
			t.Fatalf("ParsePrivateUpstreams(%s) = %v, %v; want one entry", url, upstreams, err)
		}
		upstream := upstreams[0]
		unjudged, checked := PrivateUpstreamRefusedOnEveryBroker(upstream)
		bare, wide := PrivateUpstreamDialable(upstream, nil, nil), PrivateUpstreamDialable(upstream, nil, everything)
		switch {
		case checked != nil:
			if unjudged.IsValid() || bare == nil || wide == nil || bare.Error() != checked.Error() || wide.Error() != checked.Error() {
				t.Errorf("%s: the check refuses it (%v, unjudged %v); the start, with no ranges and with every address as a range, answers %v and %v; want the same refusal", url, checked, unjudged, bare, wide)
			}
		case unjudged.IsValid():
			if bare == nil || !strings.Contains(bare.Error(), " names "+unjudged.String()+", ") || wide != nil {
				t.Errorf("%s: the check answers %s unjudged; the start answers %v with no ranges and %v with every address as a range; want a refusal of that address and none", url, unjudged, bare, wide)
			}
		default:
			if bare != nil || wide != nil {
				t.Errorf("%s: the check takes it and judges it; the start answers %v and %v; want it taken with any ranges", url, bare, wide)
			}
		}
		for _, text := range []string{"", "34.118.224.0/20", "64:ff9b::/96", "0.0.0.0/0, ::/0"} {
			ranges, err := ParseAirlockClusterRanges(text)
			if err != nil {
				t.Fatalf("ParseAirlockClusterRanges(%q): %v", text, err)
			}
			checked := PrivateUpstreamDialable(upstream, nil, ranges)
			e := airlockEnv()
			e[setting] = "dispatch.test=" + url
			e["BROKER_AIRLOCK_CLUSTER_RANGES"] = text
			_, started := Load(env(e))
			if (checked == nil) != (started == nil) || checked != nil && checked.Error() != started.Error() {
				t.Errorf("%s with the ranges %q: the check answers %v; Load answers %v; want Load's answer", url, text, checked, started)
			}
		}
	}
}

func privateEntry() proxyrules.Binding {
	entry := resultsEntry()
	entry.Inline.Hosts = []string{"dispatch.test"}
	return entry
}

// If this test fails because it is brittle, delete it.
func TestAPrivateUpstreamNeedsOneBindingEntry(t *testing.T) {
	const setting = "BROKER_PROXY_PRIVATE_UPSTREAM"
	e := airlockEnv()
	e[setting] = "dispatch.test=http://dispatch.dispatch.svc.cluster.local:8766"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load(%s): %v", setting, err)
	}
	upstreams := cfg.ProxyPrivateUpstreams
	if err := resultsStart(proxyrules.Rules{Names: []proxyrules.Binding{privateEntry()}}, upstreams, false); err != nil {
		t.Fatalf("the one entry: %v", err)
	}
	defaultHeader := privateEntry()
	defaultHeader.Inline.Headers = nil
	if err := resultsStart(proxyrules.Rules{Names: []proxyrules.Binding{defaultHeader}}, upstreams, false); err != nil {
		t.Fatalf("the entry with the default header: %v", err)
	}
	if err := resultsStart(proxyrules.Rules{}, nil, false); err != nil {
		t.Fatalf("no destination and no rules: %v", err)
	}
	pattern := proxyrules.Kind{Name: "wildcard", Hosts: []string{"*.test"}, Ways: []string{proxyrules.WaySwap}}
	for _, c := range []struct {
		name, says string
		spoil      func(*proxyrules.Rules)
	}{
		{"a profile bound to another host", "binds other.test, which no entry of BROKER_PROXY_PRIVATE_UPSTREAM names", func(r *proxyrules.Rules) { r.Names[0].Inline.Hosts = []string{"other.test"} }},
		{"a kind *.test", "the kind wildcard of BROKER_PROFILES_FILE binds dispatch.test", func(r *proxyrules.Rules) { r.Kinds = append(r.Kinds, pattern) }},
		{"a profile of no kind", "kind dpop", func(r *proxyrules.Rules) { r.Names[0].Way = "" }},
		{"no allow list", "allow list", func(r *proxyrules.Rules) { r.Names[0].Inline.Allow = nil }},
		{"an empty allow list", "allow list", func(r *proxyrules.Rules) { r.Names[0].Inline.Allow = []proxyrules.Allow{} }},
		{"a header X-Token", "Authorization header alone", func(r *proxyrules.Rules) { r.Names[0].Inline.Headers = []string{"X-Token"} }},
	} {
		rules := proxyrules.Rules{Names: []proxyrules.Binding{privateEntry()}}
		c.spoil(&rules)
		err := resultsStart(rules, upstreams, false)
		if err == nil || !strings.Contains(err.Error(), c.says) || (!strings.Contains(err.Error(), setting) && !strings.Contains(err.Error(), "DISPATCH_RESULTS_TOKEN")) {
			t.Errorf("%s: err = %v, want a refusal naming %s or DISPATCH_RESULTS_TOKEN and %q", c.name, err, setting, c.says)
			continue
		}
		if !strings.Contains(err.Error(), "BROKER_PROFILES_FILE") || strings.Contains(err.Error(), "BROKER_AIRLOCK_RULES_FILE") {
			t.Errorf("%s: err = %v, want a refusal naming BROKER_PROFILES_FILE, whose proxy blocks are the rules, and not the removed BROKER_AIRLOCK_RULES_FILE", c.name, err)
		}
	}
}

func TestRestrictedWorkerServicesRequireOneListedRegistrar(t *testing.T) {
	const target = "system:serviceaccount:remote-work:review-worker"
	const launcher = "system:serviceaccount:source-work:review-launcher"
	const other = "system:serviceaccount:source-work:other-launcher"
	const binding = "example-service=" + target
	const workerEntry = target + "=EXAMPLE=ada@example.test"
	const separateRegistration = "example-service=system:serviceaccount:source-work:other-worker"
	const restricted = "BROKER_RESTRICTED_POD_SERVICES"
	for _, tt := range []struct {
		name, restricted, pairs, services, exchangeEntry, exchangeIssuers, wantIssuer, wantSetting, want string
	}{
		{"exact", binding + "=" + launcher, "", separateRegistration, workerEntry + "==second", "first,second", "second", "", ""},
		{"omitted issuer defaults to first OIDC issuer", binding + "=" + launcher, "", separateRegistration, workerEntry, "second,first", "first", "", ""},
		{"first OIDC issuer not allowed by exchange", binding + "=" + launcher, "", separateRegistration, workerEntry, "second", "", "BROKER_EXCHANGE_ACCOUNTS", "it takes the first issuer of BROKER_K8S_OIDC_ISSUER"},
		{"login service without registration", binding + "=" + launcher, "", "", workerEntry + "==second", "first,second", "", restricted, "must name an existing service"},
		{"no registrar", binding, "", separateRegistration, workerEntry + "==second", "first,second", "", restricted, "service=pod account=registrar account"},
		{"second registrar", binding + "=" + launcher + " " + binding + "=" + other, "", separateRegistration, workerEntry + "==second", "first,second", "", restricted, "twice"},
		{"legacy registration", binding + "=" + launcher, other + "=" + target, separateRegistration, workerEntry + "==second", "first,second", "", restricted, "BROKER_POD_REGISTRARS"},
		{"broad binding", binding + "=" + launcher, "", separateRegistration + " " + binding, workerEntry + "==second", "first,second", "", restricted, "BROKER_SERVICES"},
		{"no worker exchange entry", binding + "=" + launcher, "", separateRegistration, "", "first,second", "", restricted, "exactly one pod issuer"},
		{"two issuers", binding + "=" + launcher, "", separateRegistration, workerEntry + "==first,second", "first,second", "", restricted, "exactly one pod issuer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_K8S_OIDC_ISSUER"] = "first=https://first.example.test,second=https://second.example.test"
			e["BROKER_K8S_OIDC_AUDIENCE"] = "pods"
			e["BROKER_EXCHANGE_K8S_ISSUER"] = tt.exchangeIssuers
			e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "exchange"
			e["BROKER_EXCHANGE_ACCOUNTS"] = strings.TrimSpace("system:serviceaccount:source-work:other-worker=EXAMPLE=ada@example.test==second " + tt.exchangeEntry)
			e["BROKER_SERVICE_LOGINS"] = "example-service=" + launcher + "=first example-service=" + other + "=first"
			e["BROKER_RESTRICTED_POD_SERVICES"] = tt.restricted
			e["BROKER_POD_REGISTRARS"] = tt.pairs
			e["BROKER_SERVICES"] = tt.services
			cfg, err := Load(env(e))
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantSetting) || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("config error = %v, want %s and %s", err, tt.wantSetting, tt.want)
				}
				return
			}
			if err != nil || cfg.ServicesByAccount[target] != "example-service" || cfg.PodEnrollmentRegistrars[target] != launcher ||
				!cfg.PodRegistrars.Lists(launcher, target) {
				t.Fatalf("restricted config = %v, %v; error %v", cfg.ServicesByAccount, cfg.PodEnrollmentRegistrars, err)
			}
			accounts := podsOf(cfg).Accounts
			i := slices.IndexFunc(accounts, func(a kubernetes.AccountEntry) bool { return a.Account == target })
			if i < 0 || !slices.Equal(accounts[i].Issuers, []string{tt.wantIssuer}) {
				t.Errorf("worker exchange entries = %v, want %s mapped only to %q", accounts, target, tt.wantIssuer)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheRegisteredServices(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServicesByAccount != nil {
		t.Fatalf("ServicesByAccount = %v, want nil when BROKER_SERVICES is unset", cfg.ServicesByAccount)
	}

	e := validEnv()
	e["BROKER_SERVICES"] = " example-service=system:serviceaccount:example:example-sa\tother-service=system:serviceaccount:other:other-sa\n"
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"system:serviceaccount:example:example-sa": "example-service",
		"system:serviceaccount:other:other-sa":     "other-service",
	}
	if !maps.Equal(cfg.ServicesByAccount, want) {
		t.Fatalf("ServicesByAccount = %v, want %v", cfg.ServicesByAccount, want)
	}

	e = validEnv()
	e["BROKER_SERVICES"] = "example-service=system:serviceaccount:example:example-sa example-service=system:serviceaccount:example:another-sa"
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	want = map[string]string{
		"system:serviceaccount:example:example-sa": "example-service",
		"system:serviceaccount:example:another-sa": "example-service",
	}
	if !maps.Equal(cfg.ServicesByAccount, want) {
		t.Fatalf("ServicesByAccount with two accounts for one service = %v, want %v", cfg.ServicesByAccount, want)
	}

	for _, bad := range []string{
		"other-service",
		"=system:serviceaccount:other:other-sa",
		"other-service=",
		"Other-Service=system:serviceaccount:other:other-sa",
		"other_service=system:serviceaccount:other:other-sa",
		"ada@example.com=system:serviceaccount:other:other-sa",
		"shared=system:serviceaccount:other:other-sa",
		strings.Repeat("a", 65) + "=system:serviceaccount:other:other-sa",
		"other-service=other-sa",
		"other-service=system:serviceaccount:other",
		"other-service=system:serviceaccount:Other:other-sa",
	} {
		e := validEnv()
		e["BROKER_SERVICES"] = "example-service=system:serviceaccount:example:example-sa " + bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SERVICES") || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("BROKER_SERVICES with %q: err = %v, want a refusal naming BROKER_SERVICES and the entry", bad, err)
		}
	}

	e = validEnv()
	e["BROKER_SERVICES"] = "a=system:serviceaccount:x:y b=system:serviceaccount:x:y"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SERVICES") ||
		!strings.Contains(err.Error(), "system:serviceaccount:x:y") || !strings.Contains(err.Error(), `"a"`) || !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("BROKER_SERVICES binding one account to two names: err = %v, want a refusal naming the account and both names", err)
	}

	e = validEnv()
	e["BROKER_SERVICES"] = "a=system:serviceaccount:x:y a=system:serviceaccount:x:y"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SERVICES names the service account system:serviceaccount:x:y twice for \"a\"; each account proves one service, so name it once") {
		t.Errorf("BROKER_SERVICES naming one account twice for one service: err = %v, want a refusal naming the account twice for the service", err)
	}

	for _, entry := range []string{"legion-daemon=system:serviceaccount:legion:default", "x=system:serviceaccount:kube-system:default"} {
		e = validEnv()
		e["BROKER_SERVICES"] = "example-service=system:serviceaccount:example:example-sa " + entry
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "BROKER_SERVICES") || !strings.Contains(err.Error(), strconv.Quote(entry)) ||
			!strings.Contains(err.Error(), "default service account") {
			t.Errorf("BROKER_SERVICES with %q: err = %v, want a refusal naming the entry and that it is a namespace's default service account", entry, err)
		}
	}
	e = validEnv()
	e["BROKER_SERVICES"] = "legion-daemon=system:serviceaccount:legion:default-worker other=system:serviceaccount:default:other-sa"
	if _, err := Load(env(e)); err != nil {
		t.Errorf("BROKER_SERVICES naming dedicated accounts whose name or namespace contains default: %v", err)
	}
}

const exampleVMServiceAccount = "example-fleet@example-project.iam.gserviceaccount.com"

func validVMEnv() map[string]string {
	e := validEnv()
	e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "example-broker"
	e["BROKER_VM_SERVICES"] = "example-service=" + exampleVMServiceAccount
	e["BROKER_VM_PROJECTS"] = exampleVMServiceAccount + "=example-project"
	e["BROKER_VM_INSTANCES"] = exampleVMServiceAccount + "=example-vm-*"
	return e
}

// If this test fails because it is brittle, delete it.
func TestTheVMSettingsLeaveEveryOtherFieldAlone(t *testing.T) {
	base := validEnv()
	base["BROKER_K8S_OIDC_ISSUER"] = "https://oidc.eks.example.invalid/id/EXAMPLE"
	base["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
	base["BROKER_SERVICES"] = "example-service=system:serviceaccount:example:example-sa"
	base["BROKER_SERVICE_LOGINS"] = "example-service=system:serviceaccount:example:example-login"
	base["BROKER_API_ACCOUNTS"] = "dispatch=system:serviceaccount:example-ns:example-dispatch"
	want, err := Load(env(base))
	if err != nil {
		t.Fatal(err)
	}
	withVM := maps.Clone(base)
	for _, name := range []string{"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_VM_SERVICES", "BROKER_VM_PROJECTS", "BROKER_VM_INSTANCES"} {
		withVM[name] = validVMEnv()[name]
	}
	got, err := Load(env(withVM))
	if err != nil {
		t.Fatal(err)
	}
	machines, _ := boot.ConfigOf[google.Config](got.Identity, google.Kind)
	if len(machines.Machines) == 0 {
		t.Fatal("the VM settings were not read")
	}
	got.Identity, want.Identity = boot.Settings{}, boot.Settings{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the VM settings changed another field:\n got %+v\nwant %+v", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestVMServicesRefuseInvalidDefaultOrDuplicateAccounts(t *testing.T) {
	const userManaged = "must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got "
	for _, row := range []struct{ services, want string }{
		{"example-service=not-an-email", userManaged + `"example-service=not-an-email"`},
		{"example-service=system:serviceaccount:example:example-sa", userManaged + `"example-service=system:serviceaccount:example:example-sa"`},
		{"example-service=abcde@example-project.iam.gserviceaccount.com", userManaged + `"example-service=abcde@example-project.iam.gserviceaccount.com"`},
		{"example-service=example-fleet-@example-project.iam.gserviceaccount.com", userManaged + `"example-service=example-fleet-@example-project.iam.gserviceaccount.com"`},
		{"shared=" + exampleVMServiceAccount, `not shared, got "shared=` + exampleVMServiceAccount + `"`},
		{"example-service=Example-Fleet@example-project.iam.gserviceaccount.com", "names a service account with capital letters"},
		{"example-service=system:serviceaccount:Other:x", userManaged + `"example-service=system:serviceaccount:Other:x"`},
		{"example-service=123456789-compute@developer.gserviceaccount.com", "names a project's default service account"},
		{"example-service=example-project@appspot.gserviceaccount.com", "names a project's default service account"},
		{"example-service=service-123456789012@compute-system.iam.gserviceaccount.com", "names a Google-managed service agent"},
		{"example-service=service-123456789012@gcp-sa-example.iam.gserviceaccount.com", "names a Google-managed service agent"},
		{"example-service=example-agent@gcp-sa-example.iam.gserviceaccount.com", "names a Google-managed service agent"},
		{"example-service=service-org-123456789012@gcp-sa-example.iam.gserviceaccount.com", "names a Google-managed service agent"},
		{"example-service=" + exampleVMServiceAccount + " another-service=" + exampleVMServiceAccount, `for both "example-service" and "another-service"`},
		{"example-service=" + exampleVMServiceAccount + " example-service=" + exampleVMServiceAccount, `twice for "example-service"`},
		{"example-service=" + exampleVMServiceAccount + ".attacker.example", userManaged + `"example-service=` + exampleVMServiceAccount + `.attacker.example"`},
		{"example-service=person@example.com", userManaged + `"example-service=person@example.com"`},
		{"example-service=example-fleet@" + strings.Repeat("a", 31) + ".iam.gserviceaccount.com", userManaged + `"example-service=example-fleet@` + strings.Repeat("a", 31) + `.iam.gserviceaccount.com"`},
		{"Example_Service=" + exampleVMServiceAccount, `at most 64, not shared, got "Example_Service=` + exampleVMServiceAccount + `"`},
		{"=" + exampleVMServiceAccount, `at most 64, not shared, got "=` + exampleVMServiceAccount + `"`},
		{strings.Repeat("a", 65) + "=" + exampleVMServiceAccount, `at most 64, not shared, got "` + strings.Repeat("a", 65) + "=" + exampleVMServiceAccount + `"`},
	} {
		e := validVMEnv()
		e["BROKER_VM_SERVICES"] = row.services
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_VM_SERVICES ") || !strings.Contains(err.Error(), row.want) {
			t.Errorf("Load(BROKER_VM_SERVICES=%q) = %v, want a refusal naming the setting and %q", row.services, err, row.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestVMServicesNeedTheGoogleAudience(t *testing.T) {
	for _, audience := range []string{"", " \t"} {
		for setting, value := range map[string]string{
			"BROKER_VM_SERVICES":            "example-service=" + exampleVMServiceAccount,
			"BROKER_VM_PROJECTS":            exampleVMServiceAccount + "=example-project",
			"BROKER_VM_INSTANCES":           exampleVMServiceAccount + "=example-vm-*",
			"BROKER_VM_EXCHANGE_ACCOUNTS":   exampleVMServiceAccount + "=EXAMPLE=ada@example.com",
			"BROKER_SIGNIN_DEVICE_AUDIENCE": "not-a-secret-device-client",
		} {
			e := validEnv()
			e["BROKER_GOOGLE_OIDC_AUDIENCE"] = audience
			e[setting] = value
			_, err := Load(env(e))
			if want := setting + " needs BROKER_GOOGLE_OIDC_AUDIENCE"; err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("Load with only %s and audience %q = %v, want a refusal starting %q", setting, audience, err, want)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestGoogleAPIAccountsAndVMServicesAreIndependent(t *testing.T) {
	const noGoogleCaller = "BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller"
	for _, row := range []struct {
		name                                string
		api, kubernetes, audience, services bool
		wantError                           string
	}{
		{name: "neither caller"},
		{name: "audience only", audience: true, wantError: noGoogleCaller},
		{name: "audience with only a Kubernetes API caller", kubernetes: true, audience: true, wantError: noGoogleCaller},
		{name: "API caller without audience", api: true, wantError: "BROKER_GOOGLE_OIDC_AUDIENCE"},
		{name: "VM caller without audience", services: true, wantError: "BROKER_GOOGLE_OIDC_AUDIENCE"},
		{name: "both callers without audience", api: true, services: true, wantError: "BROKER_GOOGLE_OIDC_AUDIENCE"},
		{name: "API caller only", api: true, audience: true},
		{name: "VM caller only", audience: true, services: true},
		{name: "both callers", api: true, audience: true, services: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			if row.kubernetes {
				e = withK8sIssuer()
				e["BROKER_API_ACCOUNTS"] = "dispatch=system:serviceaccount:example-ns:example-dispatch"
			}
			if row.api {
				e["BROKER_API_ACCOUNTS"] = "listener=google:" + exampleListenerAccount
			}
			if row.audience {
				e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "not-a-secret-broker"
			}
			if row.services {
				e["BROKER_VM_SERVICES"] = "example-service=" + exampleVMServiceAccount
			}
			cfg, err := Load(env(e))
			if row.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantError) {
					t.Fatalf("Load = %v, want a refusal naming %s", err, row.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if row.api {
				caller, _ := api.AccountFor("listener")
				if want := map[identity.Account]api.Account{{Kind: google.Kind, Address: exampleListenerAccount}: caller}; !reflect.DeepEqual(cfg.APIAccounts, want) {
					t.Fatalf("APIAccounts = %v, want %v", cfg.APIAccounts, want)
				}
			}
			machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
			if !row.services && machines.Machines != nil {
				t.Fatalf("the google provider's machines = %v, want none without BROKER_VM_SERVICES", machines.Machines)
			}
			if row.services && len(machines.Machines) != 1 {
				t.Fatalf("the google provider's machines = %v, want the listed VM service", machines.Machines)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestVMCallerSettingsNeedVMServices(t *testing.T) {
	for setting, value := range map[string]string{
		"BROKER_VM_PROJECTS":            exampleVMServiceAccount + "=example-project",
		"BROKER_VM_INSTANCES":           exampleVMServiceAccount + "=example-vm-*",
		"BROKER_VM_EXCHANGE_ACCOUNTS":   exampleVMServiceAccount + "=EXAMPLE=ada@example.com",
		"BROKER_SIGNIN_DEVICE_AUDIENCE": "not-a-secret-device-client",
	} {
		for _, apiCaller := range []string{"", "listener=google:" + exampleListenerAccount} {
			for _, services := range []string{"", " \t\n"} {
				t.Run(setting+"/API="+strconv.FormatBool(apiCaller != "")+"/services="+strconv.Quote(services), func(t *testing.T) {
					e := validEnv()
					e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "not-a-secret-broker"
					e["BROKER_API_ACCOUNTS"] = apiCaller
					e["BROKER_VM_SERVICES"] = services
					e[setting] = value
					_, err := Load(env(e))
					if err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "BROKER_VM_SERVICES") {
						t.Fatalf("Load with %s but no VM services = %v, want a refusal naming both settings", setting, err)
					}
				})
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAccountBoundByTheKubernetesServicesIsRefusedAsAVMAccount(t *testing.T) {
	e := validVMEnv()
	e["BROKER_K8S_OIDC_ISSUER"] = "https://oidc.eks.example.invalid/id/EXAMPLE"
	e["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
	e["BROKER_SERVICE_LOGINS"] = "example-service=" + exampleVMServiceAccount
	_, err := Load(env(e))
	if want := "BROKER_SERVICE_LOGINS must be <service>=system:serviceaccount:<namespace>:<name> entries"; err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), exampleVMServiceAccount) {
		t.Fatalf("Load with a Google account in BROKER_SERVICE_LOGINS = %v, want a refusal starting %q and naming the account", err, want)
	}

	const subject = "system:serviceaccount:example:example-sa"
	e = validVMEnv()
	e["BROKER_SERVICES"] = "example-service=" + subject
	e["BROKER_VM_SERVICES"] = "example-service=" + subject
	e["BROKER_VM_PROJECTS"] = subject + "=example-project"
	e["BROKER_VM_INSTANCES"] = subject + "=example-vm-*"
	_, err = Load(env(e))
	if want := `BROKER_VM_SERVICES must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got "example-service=` + subject + `"`; err == nil || err.Error() != want {
		t.Fatalf("Load with a Kubernetes subject in BROKER_VM_SERVICES = %v, want %q", err, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheServiceLogins(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceLogins != nil {
		t.Fatalf("ServiceLogins = %v, want nil when BROKER_SERVICE_LOGINS is unset", cfg.ServiceLogins)
	}
	withIssuer := func() map[string]string {
		e := validEnv()
		e["BROKER_K8S_OIDC_ISSUER"] = "https://oidc.eks.example.invalid/id/EXAMPLE"
		e["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
		return e
	}
	e := withIssuer()
	e["BROKER_SERVICE_LOGINS"] = " legion-daemon=system:serviceaccount:legion-system:legion-daemon-a\nlegion-daemon=system:serviceaccount:legion-system:legion-daemon-b "
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]enroll.ServiceLogin{
		"system:serviceaccount:legion-system:legion-daemon-a": {Service: "legion-daemon", Issuers: []string{""}},
		"system:serviceaccount:legion-system:legion-daemon-b": {Service: "legion-daemon", Issuers: []string{""}},
	}
	if !reflect.DeepEqual(cfg.ServiceLogins, want) {
		t.Fatalf("ServiceLogins = %v, want %v", cfg.ServiceLogins, want)
	}

	for _, bad := range []string{
		"legion-daemon", "=system:serviceaccount:a:b", "shared=system:serviceaccount:a:b", "Legion=system:serviceaccount:a:b",
		"legion-daemon=system:serviceaccount:legion-system:*", "legion-daemon=system:serviceaccount:*:legion-daemon", "legion-daemon=legion-daemon-a",
	} {
		e := withIssuer()
		e["BROKER_SERVICE_LOGINS"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SERVICE_LOGINS") || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("BROKER_SERVICE_LOGINS = %q: err = %v, want a refusal naming the setting and the entry", bad, err)
		}
	}
	e = withIssuer()
	e["BROKER_SERVICE_LOGINS"] = "a=system:serviceaccount:x:y b=system:serviceaccount:x:y"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "system:serviceaccount:x:y") {
		t.Errorf("BROKER_SERVICE_LOGINS naming one account twice: err = %v, want a refusal naming the account", err)
	}
	e = withIssuer()
	e["BROKER_SERVICE_LOGINS"] = "legion-daemon=system:serviceaccount:legion-system:default"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SERVICE_LOGINS") || !strings.Contains(err.Error(), "default service account") {
		t.Errorf("BROKER_SERVICE_LOGINS naming a default account: err = %v, want a refusal naming the setting and the default account", err)
	}
	e = withIssuer()
	e["BROKER_SERVICES"] = "legion-daemon=system:serviceaccount:legion:legion-worker"
	e["BROKER_SERVICE_LOGINS"] = "legion-daemon=system:serviceaccount:legion-system:legion-daemon-a"
	if _, err := Load(env(e)); err != nil {
		t.Errorf("BROKER_SERVICE_LOGINS beside a BROKER_SERVICES binding another account: %v", err)
	}
	e = validEnv()
	e["BROKER_SERVICE_LOGINS"] = "legion-daemon=system:serviceaccount:legion-system:legion-daemon-a"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_K8S_OIDC_ISSUER") {
		t.Errorf("BROKER_SERVICE_LOGINS with no token issuer: err = %v, want a refusal naming BROKER_K8S_OIDC_ISSUER", err)
	}
}

func TestLoadTakesOneAccountInBothServiceLists(t *testing.T) {
	const account = "system:serviceaccount:legion:agent-session"
	e := withK8sIssuer()
	e["BROKER_SERVICES"] = "legion-daemon=" + account
	e["BROKER_SERVICE_LOGINS"] = "legion-daemon=" + account
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load(one account in both service lists) = %v, want no refusal", err)
	}
	want := map[string]string{account: "legion-daemon"}
	if !maps.Equal(cfg.ServicesByAccount, want) {
		t.Errorf("ServicesByAccount = %v, want %v", cfg.ServicesByAccount, want)
	}
	if wantLogins := map[string]enroll.ServiceLogin{account: {Service: "legion-daemon", Issuers: []string{""}}}; !reflect.DeepEqual(cfg.ServiceLogins, wantLogins) {
		t.Errorf("ServiceLogins = %v, want %v", cfg.ServiceLogins, wantLogins)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheEnrollersSettingIsRead(t *testing.T) {
	const good = "legion-daemon=legion-worker"
	withEnrollers := func(value string, set bool) map[string]string {
		e := withK8sIssuer()
		e["BROKER_SERVICE_LOGINS"] = "legion-daemon=system:serviceaccount:legion-system:legion-daemon-legion other-launcher=system:serviceaccount:other:other-daemon"
		e["BROKER_SERVICES"] = "legion-worker=system:serviceaccount:legion:legion-worker legion-cache=system:serviceaccount:legion:legion-cache"
		if set {
			e["BROKER_SERVICE_ENROLLERS"] = value
		}
		return e
	}
	for _, row := range []struct {
		name    string
		value   string
		set     bool
		refused []string
		want    map[string][]string
		split   bool
	}{
		{name: "unset"},
		{name: "empty", set: true},
		{name: "white space alone", value: " \n\t ", set: true},
		{
			name: "two entries of two enrollers", value: " legion-daemon=legion-worker\n\tother-launcher=legion-cache ", set: true,
			want: map[string][]string{"legion-daemon": {"legion-worker"}, "other-launcher": {"legion-cache"}},
		},
		{
			name: "two entries of one enroller", value: "legion-daemon=legion-worker legion-daemon=legion-cache", set: true,
			want: map[string][]string{"legion-daemon": {"legion-worker", "legion-cache"}},
		},
		{
			name: "the worker split's value", value: good, set: true,
			want:  map[string][]string{"legion-daemon": {"legion-worker"}},
			split: true,
		},
		{
			name: "an entry with no =", value: good + " legion-daemon", set: true,
			refused: []string{"BROKER_SERVICE_ENROLLERS", strconv.Quote("legion-daemon")},
		},
		{
			name: "a pod service BROKER_SERVICES binds no account to", value: good + " legion-daemon=nobody", set: true,
			refused: []string{"BROKER_SERVICE_ENROLLERS", strconv.Quote("legion-daemon=nobody"), "BROKER_SERVICES"},
		},
		{
			name: "an enroller no BROKER_SERVICE_LOGINS entry logs in as", value: good + " nobody=legion-worker", set: true,
			refused: []string{"BROKER_SERVICE_ENROLLERS", strconv.Quote("nobody=legion-worker"), "BROKER_SERVICE_LOGINS"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := Load(env(withEnrollers(row.value, row.set)))
			for _, name := range row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("Load = %v, want a refusal naming %s", err, strings.Join(row.refused, " and "))
				}
			}
			if len(row.refused) > 0 {
				return
			}
			if err != nil {
				t.Fatalf("Load = %v, want no refusal", err)
			}
			if row.split {
				logsIn := slices.ContainsFunc(slices.Collect(maps.Values(cfg.ServiceLogins)), func(login enroll.ServiceLogin) bool { return login.Service == "legion-daemon" })
				bound := slices.Contains(slices.Collect(maps.Values(cfg.ServicesByAccount)), "legion-daemon")
				if !logsIn || bound {
					t.Fatalf("ServiceLogins = %v and ServicesByAccount = %v, want a login of legion-daemon and no account bound to it: the row no longer models Legion's worker split", cfg.ServiceLogins, cfg.ServicesByAccount)
				}
			}
			if !reflect.DeepEqual(cfg.ServiceEnrollers, row.want) {
				t.Fatalf("ServiceEnrollers = %#v, want exactly %#v", cfg.ServiceEnrollers, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRegistrarSettings(t *testing.T) {
	const (
		daemonA = "system:serviceaccount:legion-system:legion-daemon-a"
		daemonB = "system:serviceaccount:legion-system:legion-daemon-b"
		worker  = "system:serviceaccount:legion:worker"
		other   = "system:serviceaccount:legion:other"
	)
	user, account, curve, _ := natsSeeds(t)
	withAudiences := func(set map[string]string) map[string]string {
		e := withK8sIssuer()
		e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch-exchange"
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
		e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "fixture-listener"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		e["BROKER_NATS_K8S_AUDIENCE"] = "envoy-nats"
		maps.Copy(e, set)
		return e
	}
	withoutIssuer := func(set map[string]string) map[string]string {
		e := validEnv()
		maps.Copy(e, set)
		return e
	}
	list := func(entries string) map[string]string { return map[string]string{"BROKER_POD_REGISTRARS": entries} }
	audience := func(value string) map[string]string {
		return map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": value}
	}
	for _, row := range []struct {
		name       string
		env        map[string]string
		refused    []string
		registrars api.PodRegistrars
		audience   string
	}{
		{name: "both unset", env: validEnv()},
		{
			name: "an entry with no =", env: withAudiences(list(daemonA)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote(daemonA)},
		},
		{
			name: "an entry with two =", env: withAudiences(list(daemonA + "=" + worker + "=" + other)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote(daemonA + "=" + worker + "=" + other)},
		},
		{
			name: "an entry naming no registrar", env: withAudiences(list("=" + worker)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote("=" + worker)},
		},
		{
			name: "a registrar that is a service's name", env: withAudiences(list("legion-daemon=" + worker)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote("legion-daemon=" + worker)},
		},
		{
			name: "a registrar that is a Google account", env: withAudiences(list(google.AccountTag + exampleListenerAccount + "=" + worker)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote(google.AccountTag + exampleListenerAccount + "=" + worker)},
		},
		{
			name: "a pod account that is no subject", env: withAudiences(list(daemonA + "=example-worker")),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote(daemonA + "=example-worker")},
		},
		{
			name: "a namespace's default account as the registrar", env: withAudiences(list("system:serviceaccount:legion-system:default=" + worker)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote("system:serviceaccount:legion-system:default=" + worker), "default service account"},
		},
		{
			name: "a namespace's default account as the pod account", env: withAudiences(list(daemonA + "=system:serviceaccount:legion:default")),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote(daemonA + "=system:serviceaccount:legion:default"), "default service account"},
		},
		{
			name: "one pair given twice", env: withAudiences(list(daemonA + "=" + worker + " " + daemonA + "=" + worker)),
			refused: []string{"BROKER_POD_REGISTRARS", strconv.Quote(daemonA + "=" + worker), "twice"},
		},
		{
			name: "the list with no cluster issuer", env: withoutIssuer(list(daemonA + "=" + worker)),
			refused: []string{"BROKER_POD_REGISTRARS", "BROKER_K8S_OIDC_ISSUER"},
		},
		{
			name: "the audience equal to the broker's own", env: withAudiences(audience(" agent-secrets\n")),
			refused: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			name: "the audience equal to the second listed audience",
			env: withAudiences(map[string]string{
				"BROKER_K8S_OIDC_AUDIENCE":         "agent-secrets example-pod-new",
				"BROKER_POD_REGISTRATION_AUDIENCE": "example-pod-new",
			}),
			refused: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			name: "the audience equal to the token exchange's", env: withAudiences(audience("dispatch-exchange")),
			refused: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_EXCHANGE_K8S_AUDIENCE"},
		},
		{
			name: "the audience equal to the NATS auth service's", env: withAudiences(audience("envoy-nats")),
			refused: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_NATS_K8S_AUDIENCE"},
		},
		{
			name: "the audience with no cluster issuer", env: withoutIssuer(audience("legion-broker-registration")),
			refused: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_K8S_OIDC_ISSUER"},
		},
		{
			name: "a registrar with two pod accounts, a pod account with two registrars and a self-pair",
			env: withAudiences(map[string]string{
				"BROKER_POD_REGISTRARS":            " " + daemonA + "=" + worker + "\n" + daemonA + "=" + other + "\t" + daemonB + "=" + worker + " " + daemonB + "=" + daemonB + " ",
				"BROKER_POD_REGISTRATION_AUDIENCE": " legion-broker-registration ",
			}),
			registrars: api.PodRegistrars{{Registrar: daemonA, Pod: worker}: {}, {Registrar: daemonA, Pod: other}: {}, {Registrar: daemonB, Pod: worker}: {}, {Registrar: daemonB, Pod: daemonB}: {}},
			audience:   "legion-broker-registration",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := Load(env(row.env))
			for _, name := range row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("Load = %v, want a refusal naming %s", err, strings.Join(row.refused, " and "))
				}
			}
			if len(row.refused) > 0 {
				return
			}
			if err != nil {
				t.Fatalf("Load = %v, want no refusal", err)
			}
			pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
			audience := pods.PodRegistrationAudience
			if !maps.Equal(cfg.PodRegistrars, row.registrars) || audience != row.audience {
				t.Fatalf("Load read the pairs %v and the audience %q, want exactly %v and %q", cfg.PodRegistrars, audience, row.registrars, row.audience)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestThePodTokenAudienceSettingIsAList(t *testing.T) {
	user, account, curve, _ := natsSeeds(t)
	issuer := withK8sIssuer()["BROKER_K8S_OIDC_ISSUER"]
	pod := func(audiences string, set map[string]string) map[string]string {
		e := withK8sIssuer()
		e["BROKER_K8S_OIDC_AUDIENCE"] = audiences
		maps.Copy(e, set)
		return e
	}
	natsAudience := map[string]string{
		"BROKER_NATS_URLS":                 "nats://hub-a:4222, nats://hub-b:4222",
		"BROKER_NATS_LEGION_PROJECTS":      "FIXTURE",
		"BROKER_NATS_LISTENER_MACHINE_IDS": "dev-stack",
		"BROKER_NATS_SEED_FILE":            user,
		"BROKER_NATS_ISSUER_SEED_FILE":     account,
		"BROKER_NATS_XKEY_SEED_FILE":       curve,
		"BROKER_NATS_SERVICES":             "listener/dev-stack/*=system:serviceaccount:example-ns:example-listener",
		"BROKER_NATS_K8S_AUDIENCE":         "example-envoy-nats",
	}
	everyOther := maps.Clone(natsAudience)
	everyOther["BROKER_EXCHANGE_K8S_AUDIENCE"] = "example-exchange"
	everyOther["BROKER_POD_REGISTRATION_AUDIENCE"] = "example-pod-registration"
	withNeither := validEnv()
	withoutIssuer := validEnv()
	withoutIssuer["BROKER_K8S_OIDC_AUDIENCE"] = "example-pod-new example-pod-old"
	for _, row := range []struct {
		name                         string
		env                          map[string]string
		refused                      []string
		issuer                       string
		audiences                    []string
		exchange, registration, nats string
	}{
		{
			name: "C1 two audiences", env: pod("example-pod-new example-pod-old", nil),
			issuer: issuer, audiences: []string{"example-pod-new", "example-pod-old"},
		},
		{
			name: "C2 three audiences between spaces, a tab and a line feed", env: pod(" example-a\texample-b\nexample-c ", nil),
			issuer: issuer, audiences: []string{"example-a", "example-b", "example-c"},
		},
		{
			name: "C3 one audience", env: pod("example-pod-new", nil),
			issuer: issuer, audiences: []string{"example-pod-new"},
		},
		{
			name: "C4 white space alone", env: pod(" \t\n ", nil),
			refused: []string{"BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			name: "C5 an audience listed twice", env: pod("example-pod-new example-pod-new", nil),
			refused: []string{"BROKER_K8S_OIDC_AUDIENCE", strconv.Quote("example-pod-new"), "twice"},
		},
		{name: "C6 neither setting", env: withNeither},
		{
			name: "C7 the audience with no issuer", env: withoutIssuer,
			refused: []string{"BROKER_K8S_OIDC_ISSUER"},
		},
		{
			name: "C8 the second listed audience equal to the exchange's", env: pod("example-pod-new example-exchange", map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": "example-exchange"}),
			refused: []string{"BROKER_K8S_OIDC_AUDIENCE", "BROKER_EXCHANGE_K8S_AUDIENCE"},
		},
		{
			name: "C9 one listed audience equal to the exchange's", env: pod("example-exchange", map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": "example-exchange"}),
			refused: []string{"BROKER_K8S_OIDC_AUDIENCE", "BROKER_EXCHANGE_K8S_AUDIENCE"},
		},
		{
			name: "C10 the second listed audience equal to the NATS auth service's", env: pod("example-pod-new example-envoy-nats", natsAudience),
			refused: []string{"BROKER_K8S_OIDC_AUDIENCE", "BROKER_NATS_K8S_AUDIENCE"},
		},
		{
			name: "C11 every other audience set and different from both listed", env: pod("example-pod-new example-pod-old", everyOther),
			issuer: issuer, audiences: []string{"example-pod-new", "example-pod-old"},
			exchange: "example-exchange", registration: "example-pod-registration", nats: "example-envoy-nats",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := Load(env(row.env))
			for _, name := range row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("Load = %v, want a refusal naming %s", err, strings.Join(row.refused, " and "))
				}
			}
			if len(row.refused) > 0 {
				return
			}
			if err != nil {
				t.Fatalf("Load = %v, want no refusal", err)
			}
			pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
			var issuers []oidc.NamedIssuer
			if row.issuer != "" {
				issuers = []oidc.NamedIssuer{{URL: row.issuer}}
			}
			if !reflect.DeepEqual(pods.Issuers, issuers) || !reflect.DeepEqual(pods.Audiences, row.audiences) {
				t.Fatalf("Load read the issuers %+v and the audiences %#v, want exactly %+v and %#v", pods.Issuers, pods.Audiences, issuers, row.audiences)
			}
			if pods.ExchangeAudience != row.exchange || pods.PodRegistrationAudience != row.registration || pods.NATSAudience != row.nats {
				t.Fatalf("Load read the exchange audience %q, the registration audience %q and the NATS audience %q, want %q, %q and %q", pods.ExchangeAudience, pods.PodRegistrationAudience, pods.NATSAudience, row.exchange, row.registration, row.nats)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesTheIssuerAsAudience(t *testing.T) {
	user, account, curve, _ := natsSeeds(t)
	issuer := withK8sIssuer()["BROKER_K8S_OIDC_ISSUER"]
	own := func(set map[string]string) map[string]string {
		e := withK8sIssuer()
		e["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets " + issuer + "/broker"
		e["BROKER_EXCHANGE_K8S_AUDIENCE"] = issuer + "/exchange"
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
		e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "fixture-listener"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		e["BROKER_NATS_K8S_AUDIENCE"] = issuer + "/nats"
		e["BROKER_POD_REGISTRATION_AUDIENCE"] = issuer + "/registration"
		maps.Copy(e, set)
		return e
	}
	for _, row := range []struct {
		name    string
		env     map[string]string
		refused string
	}{
		{
			name: "a listed audience beside another", env: own(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": "agent-secrets " + issuer}),
			refused: "BROKER_K8S_OIDC_AUDIENCE",
		},
		{
			name: "the token exchange's audience", env: own(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": issuer}),
			refused: "BROKER_EXCHANGE_K8S_AUDIENCE",
		},
		{
			name: "the NATS auth service's audience", env: own(map[string]string{"BROKER_NATS_K8S_AUDIENCE": issuer}),
			refused: "BROKER_NATS_K8S_AUDIENCE",
		},
		{
			name: "the registration audience", env: own(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": issuer}),
			refused: "BROKER_POD_REGISTRATION_AUDIENCE",
		},
		{
			name: "the NATS auth service's audience with a trailing /", env: own(map[string]string{"BROKER_NATS_K8S_AUDIENCE": issuer + "/"}),
			refused: "BROKER_NATS_K8S_AUDIENCE",
		},
		{
			name:    "the issuer with a trailing / and the token exchange's audience without",
			env:     own(map[string]string{"BROKER_K8S_OIDC_ISSUER": issuer + "/", "BROKER_EXCHANGE_K8S_AUDIENCE": issuer}),
			refused: "BROKER_EXCHANGE_K8S_AUDIENCE",
		},
		{name: "every audience its own, each beginning with the issuer's URL", env: own(nil)},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := Load(env(row.env))
			if row.refused != "" {
				if err == nil || !strings.Contains(err.Error(), row.refused) || !strings.Contains(err.Error(), "BROKER_K8S_OIDC_ISSUER") {
					t.Fatalf("Load = %v, want a refusal naming %s and BROKER_K8S_OIDC_ISSUER", err, row.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load = %v, want no refusal", err)
			}
			pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
			listed := []string{"agent-secrets", issuer + "/broker"}
			if !slices.Equal(pods.Audiences, listed) || pods.ExchangeAudience != issuer+"/exchange" ||
				pods.NATSAudience != issuer+"/nats" || pods.PodRegistrationAudience != issuer+"/registration" {
				t.Fatalf("Load read the listed audiences %q, the exchange audience %q, the NATS audience %q and the registration audience %q, want %q and the issuer's URL with /exchange, /nats and /registration",
					pods.Audiences, pods.ExchangeAudience, pods.NATSAudience, pods.PodRegistrationAudience, listed)
			}
		})
	}
}

const (
	sharedWorkerAccount  = "system:serviceaccount:example-ns:shared-worker"
	projectWorkerAccount = "system:serviceaccount:example-ns:project-worker"
	otherWorkerAccount   = "system:serviceaccount:example-ns:other-worker"
)

func TestSessionAccountPairsAreRead(t *testing.T) {
	for _, value := range []string{"", " \t\n "} {
		e := validEnv()
		e["BROKER_SESSION_ACCOUNT_PAIRS"] = value
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load(BROKER_SESSION_ACCOUNT_PAIRS=%q) = %v, want no refusal", value, err)
		}
		if cfg.SessionAccountPairs != nil {
			t.Errorf("SessionAccountPairs with BROKER_SESSION_ACCOUNT_PAIRS=%q = %v, want nil", value, cfg.SessionAccountPairs)
		}
	}
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SessionAccountPairs != nil {
		t.Errorf("SessionAccountPairs = %v, want nil when BROKER_SESSION_ACCOUNT_PAIRS is unset", cfg.SessionAccountPairs)
	}

	e := validEnv()
	e["BROKER_SESSION_ACCOUNT_PAIRS"] = sharedWorkerAccount + "=" + projectWorkerAccount
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	if want := [][2]string{{sharedWorkerAccount, projectWorkerAccount}}; !slices.Equal(cfg.SessionAccountPairs, want) {
		t.Errorf("SessionAccountPairs with one pair = %v, want %v, its two accounts in the order written", cfg.SessionAccountPairs, want)
	}

	e = validEnv()
	e["BROKER_SESSION_ACCOUNT_PAIRS"] = " " + sharedWorkerAccount + "=" + projectWorkerAccount + "\n\t" + projectWorkerAccount + "=" + otherWorkerAccount + " "
	if cfg, err = Load(env(e)); err != nil {
		t.Fatalf("Load(two pairs sharing an account) = %v, want no refusal: an account may be in several pairs", err)
	}
	want := [][2]string{{sharedWorkerAccount, projectWorkerAccount}, {projectWorkerAccount, otherWorkerAccount}}
	if !slices.Equal(cfg.SessionAccountPairs, want) {
		t.Errorf("SessionAccountPairs with two pairs sharing an account = %v, want %v, in the order given", cfg.SessionAccountPairs, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionAccountPairsRefuseABadEntry(t *testing.T) {
	const good = sharedWorkerAccount + "=" + projectWorkerAccount
	for _, row := range []struct{ name, entry, reason string }{
		{"no =", otherWorkerAccount, "<account>=<account>"},
		{"two =", projectWorkerAccount + "=" + otherWorkerAccount + "=" + sharedWorkerAccount, "<account>=<account>"},
		{"an empty first side", "=" + otherWorkerAccount, "<account>=<account>"},
		{"an empty second side", otherWorkerAccount + "=", "<account>=<account>"},
		{"a side that is not an account subject", projectWorkerAccount + "=other-worker", "must name system:serviceaccount:<namespace>:<name>"},
		{"a namespace's default account", projectWorkerAccount + "=system:serviceaccount:example-ns:default", "default service account"},
		{"an account paired with itself", otherWorkerAccount + "=" + otherWorkerAccount, "with itself"},
		{"the same pair repeated", good, "again"},
		{"the reversed pair repeated", projectWorkerAccount + "=" + sharedWorkerAccount, "again"},
	} {
		e := validEnv()
		e["BROKER_SESSION_ACCOUNT_PAIRS"] = good + " " + row.entry
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "BROKER_SESSION_ACCOUNT_PAIRS") || !strings.Contains(err.Error(), strconv.Quote(row.entry)) ||
			!strings.Contains(err.Error(), row.reason) {
			t.Errorf("BROKER_SESSION_ACCOUNT_PAIRS with %s, %q: err = %v, want a refusal naming the setting, the entry and %q", row.name, row.entry, err, row.reason)
		}
	}
}

func TestPaneRegistrarsAreRead(t *testing.T) {
	for _, value := range []string{"", " \t\n "} {
		e := validEnv()
		e["BROKER_PANE_REGISTRARS"] = value
		cfg, err := Load(env(e))
		if err != nil || cfg.PaneRegistrars != nil {
			t.Errorf("Load(BROKER_PANE_REGISTRARS=%q) = %v, %v; want no refusal and no registrar", value, cfg.PaneRegistrars, err)
		}
	}
	account := func(subject string) identity.Account {
		t.Helper()
		read, err := ParseAccount("BROKER_PANE_REGISTRARS", subject, subject)
		if err != nil {
			t.Fatalf("ParseAccount(%s): %v", subject, err)
		}
		return read
	}
	want := []identity.Account{account(sharedWorkerAccount), account(projectWorkerAccount)}

	e := validEnv()
	e["BROKER_PANE_REGISTRARS"] = " " + sharedWorkerAccount + "\n" + projectWorkerAccount + "\t" + sharedWorkerAccount + " "
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load(an account given twice) = %v, want no refusal: the account is listed once", err)
	}
	if !slices.Equal(cfg.PaneRegistrars, want) {
		t.Errorf("PaneRegistrars with an account given twice = %v, want %v, each account once in the order given", cfg.PaneRegistrars, want)
	}

	const malformed = "example-daemon"
	e = validEnv()
	e["BROKER_PANE_REGISTRARS"] = sharedWorkerAccount + " " + malformed + " " + projectWorkerAccount
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_PANE_REGISTRARS") || !strings.Contains(err.Error(), malformed) {
		t.Errorf("Load(BROKER_PANE_REGISTRARS naming %q) = %v, want a refusal naming the setting and the entry", malformed, err)
	}
}

func TestLoadRefusesTheRulesFileVariables(t *testing.T) {
	for name, value := range map[string]string{
		"BROKER_RULES_FILE":           "/r.yaml",
		"BROKER_RULES_S3_URI":         "s3://bucket/agent-secret-rules.yaml",
		"BROKER_RULES_RELOAD_SECONDS": "300",
	} {
		e := validEnv()
		e[name] = value
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), name+" is removed; ") || !strings.Contains(err.Error(), "tags") || !strings.Contains(err.Error(), "BROKER_PROFILES_FILE") {
			t.Fatalf("Load(%s set) = %v, want a refusal naming it, the tags that replace it and BROKER_PROFILES_FILE", name, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRequiresTheNamespaceAndItsKey(t *testing.T) {
	for name, value := range map[string]string{
		"BROKER_SECRETS_PREFIX":      "",
		"BROKER_SECRETS_KMS_KEY_ARN": "",
	} {
		e := validEnv()
		e[name] = value
		if _, err := Load(env(e)); err == nil || err.Error() != name+" is required" {
			t.Fatalf("Load(%s unset) = %v, want %q", name, err, name+" is required")
		}
	}
	for _, prefix := range []string{"example/agent-secrets", "/example/agent-secrets/", "example/agent secrets/"} {
		e := validEnv()
		e["BROKER_SECRETS_PREFIX"] = prefix
		if _, err := Load(env(e)); err == nil || !strings.HasPrefix(err.Error(), "BROKER_SECRETS_PREFIX must be") {
			t.Fatalf("Load(BROKER_SECRETS_PREFIX=%q) = %v, want a refusal naming it", prefix, err)
		}
	}
	for _, key := range []string{"alias/agent-secrets", "1234abcd-12ab-34cd-56ef-1234567890ab", "arn:aws:kms:us-east-1:111122223333:alias/agent-secrets"} {
		e := validEnv()
		e["BROKER_SECRETS_KMS_KEY_ARN"] = key
		if _, err := Load(env(e)); err == nil || !strings.HasPrefix(err.Error(), "BROKER_SECRETS_KMS_KEY_ARN must be") {
			t.Fatalf("Load(BROKER_SECRETS_KMS_KEY_ARN=%q) = %v, want a refusal naming it", key, err)
		}
	}
	cfg, err := Load(env(validEnv()))
	if err != nil || cfg.Secrets.Prefix() != "example/agent-secrets/" || cfg.Secrets.Settings()["kms_key_arn"] != validEnv()["BROKER_SECRETS_KMS_KEY_ARN"] {
		t.Fatalf("Load(valid) = %+v, %v", cfg, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheSecretStore(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil || cfg.Secrets.Store() != aws.Name || cfg.Secrets.Settings()["kms_key_arn"] != validEnv()["BROKER_SECRETS_KMS_KEY_ARN"] {
		t.Fatalf("Load(unset store) = %+v, %v; want %s", cfg.Secrets, err, aws.Name)
	}

	gcpEnv := func() map[string]string {
		e := validEnv()
		e["BROKER_SECRETS_STORE"] = gcp.Name
		e["BROKER_SECRETS_PREFIX"] = "projects/000000000000/secrets/agent-secrets-"
		delete(e, "BROKER_SECRETS_KMS_KEY_ARN")
		e["BROKER_SECRETS_KMS_KEY_NAME"] = "projects/example-project/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
		return e
	}
	cfg, err = Load(env(gcpEnv()))
	if err != nil || cfg.Secrets.Store() != gcp.Name || cfg.Secrets.Prefix() != "projects/000000000000/secrets/agent-secrets-" || cfg.Secrets.Settings()["kms_key_name"] != gcpEnv()["BROKER_SECRETS_KMS_KEY_NAME"] {
		t.Fatalf("Load(gcp) = %+v, %v", cfg.Secrets, err)
	}

	e := gcpEnv()
	e["BROKER_MINT_TARGETS"] = "ANY_OLD_VALUE"
	if _, err := Load(env(e)); err == nil || !strings.HasPrefix(err.Error(), "BROKER_MINT_TARGETS is removed; ") {
		t.Fatalf("Load(BROKER_MINT_TARGETS) = %v, want a refusal naming the removed setting", err)
	}

	for name, tc := range map[string]struct {
		edit func(map[string]string)
		want string
	}{
		"an unknown store": {func(e map[string]string) { e["BROKER_SECRETS_STORE"] = "vault" }, `BROKER_SECRETS_STORE must be one of aws-secrets-manager, gcp-secret-manager, memory, onepassword, got "vault"`},
		"gcp with the ARN set": {func(e map[string]string) {
			e["BROKER_SECRETS_KMS_KEY_ARN"] = validEnv()["BROKER_SECRETS_KMS_KEY_ARN"]
		}, "BROKER_SECRETS_KMS_KEY_ARN is not read with BROKER_SECRETS_STORE=gcp-secret-manager; it is a variable of BROKER_SECRETS_STORE=aws-secrets-manager"},
		"gcp with the 1Password token file": {func(e map[string]string) {
			e["BROKER_ONEPASSWORD_TOKEN_FILE"] = "/run/agent-secrets/onepassword-token"
		}, "BROKER_ONEPASSWORD_TOKEN_FILE is not read with BROKER_SECRETS_STORE=gcp-secret-manager; it is a variable of BROKER_SECRETS_STORE=onepassword"},
		"gcp with the 1Password daily requests": {func(e map[string]string) {
			e["BROKER_ONEPASSWORD_DAILY_REQUESTS"] = "900"
		}, "BROKER_ONEPASSWORD_DAILY_REQUESTS is not read with BROKER_SECRETS_STORE=gcp-secret-manager; it is a variable of BROKER_SECRETS_STORE=onepassword"},
		"gcp with no key name": {func(e map[string]string) { delete(e, "BROKER_SECRETS_KMS_KEY_NAME") }, "BROKER_SECRETS_KMS_KEY_NAME is required"},
		"gcp with a project id": {func(e map[string]string) {
			e["BROKER_SECRETS_PREFIX"] = "projects/example-project/secrets/agent-secrets-"
		}, "BROKER_SECRETS_PREFIX: a Google Secret Manager prefix is projects/<project number>/secrets/"},
		"gcp with an AWS prefix": {func(e map[string]string) { e["BROKER_SECRETS_PREFIX"] = "example/agent-secrets/" }, "BROKER_SECRETS_PREFIX: a Google Secret Manager prefix is projects/<project number>/secrets/"},
		"gcp with no trailing dash": {func(e map[string]string) {
			e["BROKER_SECRETS_PREFIX"] = "projects/000000000000/secrets/agent-secrets"
		}, "BROKER_SECRETS_PREFIX: a Google Secret Manager prefix is projects/<project number>/secrets/"},
		"gcp with a regional key": {func(e map[string]string) {
			e["BROKER_SECRETS_KMS_KEY_NAME"] = "projects/example-project/locations/us-west1/keyRings/r/cryptoKeys/k"
		}, "BROKER_SECRETS_KMS_KEY_NAME: a Cloud KMS key name is projects/"},
	} {
		e := gcpEnv()
		tc.edit(e)
		if _, err := Load(env(e)); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Fatalf("Load(%s) = %v, want a refusal opening %q", name, err, tc.want)
		}
	}

	awsEnv := validEnv()
	awsEnv["BROKER_SECRETS_KMS_KEY_NAME"] = gcpEnv()["BROKER_SECRETS_KMS_KEY_NAME"]
	if _, err := Load(env(awsEnv)); err == nil || !strings.HasPrefix(err.Error(), "BROKER_SECRETS_KMS_KEY_NAME is not read with BROKER_SECRETS_STORE=aws-secrets-manager; it is a variable of BROKER_SECRETS_STORE=gcp-secret-manager") {
		t.Fatalf("Load(aws with the key name set) = %v, want a refusal naming both", err)
	}

	memoryEnv := validEnv()
	memoryEnv["BROKER_SECRETS_STORE"] = "memory"
	delete(memoryEnv, "BROKER_SECRETS_KMS_KEY_ARN")
	memoryEnv["BROKER_MEMORY_SECRETS_FILE"] = "/srv/memory-secrets.json"
	cfg, err = Load(env(memoryEnv))
	if err != nil || cfg.Secrets.Store() != "memory" || cfg.Secrets.Settings()["memory_secrets_file"] != "/srv/memory-secrets.json" {
		t.Fatalf("Load(memory) = %+v, %v; want the memory store on its file", cfg.Secrets, err)
	}
	memoryEnv["BROKER_SECRETS_KMS_KEY_ARN"] = validEnv()["BROKER_SECRETS_KMS_KEY_ARN"]
	if _, err := Load(env(memoryEnv)); err == nil || err.Error() != "BROKER_SECRETS_KMS_KEY_ARN is not read with BROKER_SECRETS_STORE=memory; it is a variable of BROKER_SECRETS_STORE=aws-secrets-manager" {
		t.Fatalf("Load(memory with the ARN set) = %v, want a refusal naming both stores", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestABuildWithoutTheDefaultStoreNamesIt(t *testing.T) {
	t.Cleanup(func() { lookupStore = backends.Lookup })
	lookupStore = func(name string) (secretstore.Backend, error) {
		if name == secretstore.DefaultName {
			return nil, fmt.Errorf("BROKER_SECRETS_STORE must be one of gcp-secret-manager, memory, got %q", name)
		}
		return backends.Lookup(name)
	}
	e := validEnv()
	delete(e, "BROKER_SECRETS_STORE")
	_, err := Load(env(e))
	if want := "BROKER_SECRETS_STORE is unset, and this build holds no aws-secrets-manager store, the default"; err == nil || err.Error() != want {
		t.Fatalf("Load(no store, no default store) = %v, want %q", err, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestSecondPrefixSetting(t *testing.T) {
	const (
		prefix  = "projects/000000000000/secrets/agent-secrets-"
		keyName = "projects/example-project/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
	)
	onGCP := func() map[string]string {
		e := validEnv()
		e["BROKER_SECRETS_STORE"] = gcp.Name
		e["BROKER_SECRETS_PREFIX"] = prefix
		delete(e, "BROKER_SECRETS_KMS_KEY_ARN")
		e["BROKER_SECRETS_KMS_KEY_NAME"] = keyName
		return e
	}
	with := func(e map[string]string, second string) map[string]string {
		e["BROKER_SECRETS_SECOND_PREFIX"] = second
		return e
	}

	for name, e := range map[string]map[string]string{
		"gcp, unset":  onGCP(),
		"gcp, empty":  with(onGCP(), ""),
		"aws, unset":  validEnv(),
		"aws, empty":  with(validEnv(), ""),
		"gcp, absent": func() map[string]string { e := onGCP(); delete(e, "BROKER_SECRETS_SECOND_PREFIX"); return e }(),
	} {
		cfg, err := Load(env(e))
		if err != nil || cfg.Secrets.SecondPrefix() != "" {
			t.Fatalf("Load(%s) = second prefix %q, %v; want none, and the broker it was", name, cfg.Secrets.SecondPrefix(), err)
		}
	}
	for _, second := range []string{
		"projects/111111111111/secrets/cipher-",
		"projects/000000000000/secrets/cipher-",
	} {
		cfg, err := Load(env(with(onGCP(), second)))
		if err != nil {
			t.Fatalf("Load(gcp, second prefix %q) = %v; want both prefixes read as given", second, err)
		}
		if cfg.Secrets.SecondPrefix() != second || cfg.Secrets.Prefix() != prefix {
			t.Fatalf("Load(gcp, second prefix %q) = second prefix %q, prefix %q; want both read as given", second, cfg.Secrets.SecondPrefix(), cfg.Secrets.Prefix())
		}
	}
	onMemory := func() map[string]string {
		e := validEnv()
		e["BROKER_SECRETS_STORE"] = "memory"
		delete(e, "BROKER_SECRETS_KMS_KEY_ARN")
		e["BROKER_MEMORY_SECRETS_FILE"] = "/srv/memory-secrets.json"
		return e
	}
	if cfg, err := Load(env(with(onMemory(), "example/old-agent-secrets/"))); err != nil || cfg.Secrets.SecondPrefix() != "example/old-agent-secrets/" {
		t.Fatalf("Load(memory, second prefix) = second prefix %q, %v; want it read as given", cfg.Secrets.SecondPrefix(), err)
	}
	if _, err := Load(env(with(onMemory(), validEnv()["BROKER_SECRETS_PREFIX"]+"old-"))); err == nil || !strings.Contains(err.Error(), "one starts with the other") {
		t.Fatalf("Load(memory, a second prefix that nests) = %v; want the nesting refused", err)
	}

	for name, row := range map[string]struct {
		env  map[string]string
		says []string
	}{
		"under aws-secrets-manager": {with(validEnv(), "projects/111111111111/secrets/cipher-"),
			[]string{"is not read with BROKER_SECRETS_STORE=aws-secrets-manager", "an AWS Secrets Manager source is an ARN", "a move to another name always changes"}},
		"equal to BROKER_SECRETS_PREFIX": {with(onGCP(), prefix),
			[]string{"is BROKER_SECRETS_PREFIX itself", prefix}},
		"starting with BROKER_SECRETS_PREFIX": {with(onGCP(), prefix+"old-"),
			[]string{"BROKER_SECRETS_PREFIX", "one starts with the other", prefix + "old-"}},
		"that BROKER_SECRETS_PREFIX starts with": {with(onGCP(), "projects/000000000000/secrets/agent-"),
			[]string{"BROKER_SECRETS_PREFIX", "one starts with the other", "projects/000000000000/secrets/agent-"}},
		"that gcp.ValidPrefix refuses": {with(onGCP(), "projects/example-project/secrets/cipher-"),
			[]string{"a Google Secret Manager prefix is projects/<project number>/secrets/", "projects/example-project/secrets/cipher-"}},
		"with no trailing dash": {with(onGCP(), "projects/111111111111/secrets/cipher"),
			[]string{"a Google Secret Manager prefix is projects/<project number>/secrets/"}},
	} {
		cfg, err := Load(env(row.env))
		if err == nil {
			t.Fatalf("Load(a second prefix %s) accepted it as %q; want a refusal naming BROKER_SECRETS_SECOND_PREFIX", name, cfg.Secrets.SecondPrefix())
		}
		if !strings.HasPrefix(err.Error(), "BROKER_SECRETS_SECOND_PREFIX") {
			t.Fatalf("Load(a second prefix %s) = %v; want a refusal opening with BROKER_SECRETS_SECOND_PREFIX", name, err)
		}
		for _, said := range row.says {
			if !strings.Contains(err.Error(), said) {
				t.Fatalf("Load(a second prefix %s) = %v; want the refusal to say %q", name, err, said)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesTheDatabasePassword(t *testing.T) {
	const password = "s3" + "cret-database-password"
	const placeholderURL = "postgres://broker:${BROKER_DATABASE_PASSWORD}@db.internal.example:5432/broker"
	for _, tc := range []struct {
		name, url, password, opens string
	}{
		{name: "the variable alone", url: "postgres://broker:" + password + "@db.internal.example:5432/broker", password: password, opens: "BROKER_DATABASE_PASSWORD is removed; "},
		{name: "the placeholder alone", url: placeholderURL, opens: "BROKER_DATABASE_URL names the removed ${BROKER_DATABASE_PASSWORD} placeholder; "},
		{name: "both", url: placeholderURL, password: password, opens: "BROKER_DATABASE_PASSWORD is removed; "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_DATABASE_URL"] = tc.url
			if tc.password != "" {
				e["BROKER_DATABASE_PASSWORD"] = tc.password
			}
			_, err := Load(env(e))
			if err == nil {
				t.Fatal("Load accepted it; want a refusal naming BROKER_DATABASE_PASSWORD and why it is gone")
			}
			refusal := err.Error()
			if !strings.HasPrefix(refusal, tc.opens) {
				t.Errorf("refusal %q does not open %q", refusal, tc.opens)
			}
			for _, why := range []string{"by IAM token", "https://cybermonklabs.github.io/legion/broker/operate/#signing-in-to-rds-by-iam-token", "goes in the URL itself"} {
				if !strings.Contains(refusal, why) {
					t.Errorf("refusal %q does not say %q", refusal, why)
				}
			}
			for _, secret := range []string{password, "db.internal.example"} {
				if strings.Contains(refusal, secret) {
					t.Errorf("refusal %q prints %q, part of the password or the URL", refusal, secret)
				}
			}
		})
	}
}

const rdsHost = "example-cluster.cluster-abcdefghijkl.us-west-2.rds.amazonaws.com"

const rdsBundle = "../../../docker/rds-global-bundle.pem"

const verifiedRDSURL = "postgres://agent_secrets_broker@" + rdsHost + ":5432/agent_secrets?sslmode=verify-full&sslrootcert=" + rdsBundle

func isolatePostgresDefaults(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"PGHOST", "PGPORT", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGSSLMODE", "PGSSLROOTCERT", "PGSERVICE", "PGSERVICEFILE"} {
		t.Setenv(name, "")
	}
}

func TestLoadSignsInByIAMOnlyForAPasswordlessRDSURL(t *testing.T) {
	isolatePostgresDefaults(t)
	for _, tc := range []struct {
		name, url string
		iam       bool
	}{
		{name: "an RDS endpoint, a user and no password", url: verifiedRDSURL, iam: true},
		{name: "an RDS endpoint spelled in capitals", url: strings.Replace(verifiedRDSURL, rdsHost, strings.ToUpper(rdsHost), 1), iam: true},
		{name: "the user as a query parameter", url: "postgres://" + rdsHost + ":5432/agent_secrets?user=agent_secrets_broker&sslmode=verify-full&sslrootcert=" + rdsBundle, iam: true},
		{name: "a password in the URL", url: "postgres://agent_secrets:secret@" + rdsHost + ":5432/agent_secrets?sslmode=require"},
		{name: "a password as a query parameter", url: verifiedRDSURL + "&password=secret"},
		{name: "a password with a semicolon, which net/url drops from the query and pgx reads", url: verifiedRDSURL + "&password=sec;ret"},
		{name: "no user", url: "postgres://" + rdsHost + ":5432/agent_secrets?sslmode=require"},
		{name: "a local passwordless URL", url: "postgres://broker@127.0.0.1:5432/broker?sslmode=disable"},
		{name: "a host with the RDS suffix in the middle of its name", url: "postgres://broker@db.rds.amazonaws.com.example.net:5432/broker?sslmode=disable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_DATABASE_URL"] = tc.url
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.DatabaseIAM != tc.iam {
				t.Fatalf("DatabaseIAM = %v for %s, want %v", cfg.DatabaseIAM, tc.url, tc.iam)
			}
		})
	}
}

func TestLoadLeavesAPasswordLibpqSuppliesToSignIn(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T){
		"PGPASSWORD": func(t *testing.T) { t.Setenv("PGPASSWORD", "from-the-environment") },
		"a passfile": func(t *testing.T) {
			passfile := t.TempDir() + "/pgpass"
			if err := os.WriteFile(passfile, []byte("*:*:*:agent_secrets_broker:from-the-passfile\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PGPASSFILE", passfile)
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolatePostgresDefaults(t)
			setup(t)
			e := validEnv()
			e["BROKER_DATABASE_URL"] = verifiedRDSURL
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.DatabaseIAM {
				t.Fatalf("DatabaseIAM = true with a password from %s; pgx would sign in with that password", name)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesPGSSLROOTCERTSystemForAnIAMURL(t *testing.T) {
	isolatePostgresDefaults(t)
	t.Setenv("PGSSLROOTCERT", "system")
	e := validEnv()
	e["BROKER_DATABASE_URL"] = "postgres://agent_secrets_broker@" + rdsHost + ":5432/agent_secrets?sslmode=verify-full"
	_, err := Load(env(e))
	if err == nil || !strings.Contains(err.Error(), rdsHost) || !strings.Contains(err.Error(), "sslrootcert=system") {
		t.Fatalf("Load with PGSSLROOTCERT=system = %v, want a refusal naming the host and sslrootcert=system", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAnIAMURLThatDoesNotVerifyTheServer(t *testing.T) {
	isolatePostgresDefaults(t)
	base := "postgres://agent_secrets_broker@" + rdsHost + ":5432/agent_secrets"
	for name, tc := range map[string]struct{ url, reason string }{
		"sslmode=require":                          {base + "?sslmode=require", "its sslmode is not verify-full"},
		"sslmode=require with sslrootcert":         {base + "?sslmode=require&sslrootcert=" + rdsBundle, "its sslmode is not verify-full"},
		"no sslmode":                               {base + "?sslrootcert=" + rdsBundle, "its sslmode is not verify-full"},
		"sslmode=disable":                          {base + "?sslmode=disable", "its sslmode is not verify-full"},
		"sslmode=verify-ca":                        {base + "?sslmode=verify-ca&sslrootcert=" + rdsBundle, "its sslmode is not verify-full"},
		"verify-full without sslrootcert":          {base + "?sslmode=verify-full", "it names no sslrootcert"},
		"a later sslmode undoing verify-full":      {verifiedRDSURL + "&sslmode=require", "its sslmode is not verify-full"},
		"a second host":                            {"postgres://agent_secrets_broker@" + rdsHost + ":5432,other.example.net:5432/agent_secrets?sslmode=verify-full&sslrootcert=" + rdsBundle, "it names another host too"},
		"an sslrootcert that names no file":        {base + "?sslmode=verify-full&sslrootcert=/nonexistent/rds-bundle.pem", "unable to read CA file"},
		"an sslrootcert that holds no certificate": {base + "?sslmode=verify-full&sslrootcert=config_test.go", "unable to add CA to cert pool"},
		"sslrootcert=system":                       {base + "?sslmode=verify-full&sslrootcert=system", "sslrootcert=system"},
		"sslrootcert=system under sslmode=require": {base + "?sslmode=require&sslrootcert=system", "sslrootcert=system"},
	} {
		t.Run(name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_DATABASE_URL"] = tc.url
			cfg, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load accepted %s (DatabaseIAM %v); want a refusal naming the host", tc.url, cfg.DatabaseIAM)
			}
			for _, want := range []string{"BROKER_DATABASE_URL", rdsHost, tc.reason} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not say %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "postgres://") {
				t.Errorf("refusal %q quotes the URL; it should name the host alone", err)
			}
		})
	}
}

func withK8sIssuer() map[string]string {
	e := validEnv()
	e["BROKER_K8S_OIDC_ISSUER"] = "https://oidc.eks.example.invalid/id/EXAMPLE"
	e["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
	return e
}

func withExchange() map[string]string {
	e := withK8sIssuer()
	e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch-exchange"
	return e
}

const exampleListenerAccount = "example-listener@example-project.iam.gserviceaccount.com"

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheAPIAccounts(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIAccounts != nil {
		t.Fatalf("APIAccounts = %v, want none when BROKER_API_ACCOUNTS is unset", cfg.APIAccounts)
	}
	e := withK8sIssuer()
	e["BROKER_API_ACCOUNTS"] = " dispatch=system:serviceaccount:example-ns:example-dispatch\nlistener=system:serviceaccount:example-ns:example-listener "
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	dispatchCaller, _ := api.AccountFor("dispatch")
	dispatchCaller.Issuers = []string{""}
	listenerCaller, _ := api.AccountFor("listener")
	listenerCaller.Issuers = []string{""}
	want := map[identity.Account]api.Account{
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}: dispatchCaller,
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-listener"}: listenerCaller,
	}
	if !reflect.DeepEqual(cfg.APIAccounts, want) {
		t.Fatalf("APIAccounts = %v, want %v and no Google caller", cfg.APIAccounts, want)
	}
	for _, bad := range []string{
		"dispatch", "=system:serviceaccount:a:b", "Dispatch=system:serviceaccount:a:b",
		"dispatch=example-dispatch", "dispatch=system:serviceaccount:example-ns:default",
	} {
		e := withK8sIssuer()
		e["BROKER_API_ACCOUNTS"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_API_ACCOUNTS") || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("BROKER_API_ACCOUNTS = %q: err = %v, want a refusal naming the setting and the entry", bad, err)
		}
	}
	e = withK8sIssuer()
	e["BROKER_API_ACCOUNTS"] = "dispatch=system:serviceaccount:x:y listener=system:serviceaccount:x:y"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "system:serviceaccount:x:y") {
		t.Errorf("BROKER_API_ACCOUNTS naming one account twice: err = %v, want a refusal naming the account", err)
	}
	e = validEnv()
	e["BROKER_API_ACCOUNTS"] = "dispatch=system:serviceaccount:example-ns:example-dispatch"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_K8S_OIDC_ISSUER") {
		t.Errorf("BROKER_API_ACCOUNTS with no token issuer: err = %v, want a refusal naming BROKER_K8S_OIDC_ISSUER", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsAGoogleAPIAccount(t *testing.T) {
	listenerCaller, _ := api.AccountFor("listener")
	dispatchCaller, _ := api.AccountFor("dispatch")
	dispatchCaller.Issuers = []string{""}

	e := validVMEnv()
	e["BROKER_API_ACCOUNTS"] = "listener=google:" + exampleListenerAccount
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	wantGoogle := map[identity.Account]api.Account{{Kind: google.Kind, Address: exampleListenerAccount}: listenerCaller}
	if !reflect.DeepEqual(cfg.APIAccounts, wantGoogle) {
		t.Fatalf("APIAccounts = %v, want %v and no Kubernetes caller: a Google entry needs no cluster at all", cfg.APIAccounts, wantGoogle)
	}

	both := validVMEnv()
	both["BROKER_K8S_OIDC_ISSUER"] = "https://oidc.eks.example.invalid/id/EXAMPLE"
	both["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
	both["BROKER_API_ACCOUNTS"] = "dispatch=system:serviceaccount:example-ns:example-dispatch listener=google:" + exampleListenerAccount
	cfg, err = Load(env(both))
	if err != nil {
		t.Fatal(err)
	}
	want := map[identity.Account]api.Account{
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}: dispatchCaller,
		{Kind: google.Kind, Address: exampleListenerAccount}:                                  listenerCaller,
	}
	if !reflect.DeepEqual(cfg.APIAccounts, want) {
		t.Fatalf("APIAccounts = %v; want %v: each entry keyed by its own kind, which its token is verified as", cfg.APIAccounts, want)
	}

	noAudience := validEnv()
	noAudience["BROKER_API_ACCOUNTS"] = "listener=google:" + exampleListenerAccount
	_, err = Load(env(noAudience))
	if err == nil || !strings.Contains(err.Error(), "BROKER_GOOGLE_OIDC_AUDIENCE") {
		t.Errorf("a Google API account with no Google audience: err = %v, want a refusal naming BROKER_GOOGLE_OIDC_AUDIENCE, the audience its token must carry", err)
	}
	if err != nil && strings.Contains(err.Error(), "BROKER_K8S_OIDC_ISSUER") {
		t.Errorf("a Google API account was refused for the cluster's issuer: %v: a Google caller presents no Kubernetes token", err)
	}

	for _, bad := range []string{
		"listener=google:",
		"listener=google:example-listener@example-project.IAM.gserviceaccount.com",
		"listener=google:123456789-compute@developer.gserviceaccount.com",
		"listener=google:service-123456@gcp-sa-pubsub.iam.gserviceaccount.com",
		"listener=google:ada@example.com",
	} {
		e := validVMEnv()
		e["BROKER_API_ACCOUNTS"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_API_ACCOUNTS") || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("BROKER_API_ACCOUNTS = %q: err = %v, want a refusal naming the setting and the entry", bad, err)
		}
	}

	twice := validVMEnv()
	twice["BROKER_API_ACCOUNTS"] = "dispatch=google:" + exampleListenerAccount + " listener=google:" + exampleListenerAccount
	if _, err := Load(env(twice)); err == nil || !strings.Contains(err.Error(), exampleListenerAccount) {
		t.Errorf("BROKER_API_ACCOUNTS naming one Google account twice: err = %v, want a refusal naming the account", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesACallerTheBrokerDoesNotKnow(t *testing.T) {
	e := withK8sIssuer()
	const entry = "dispatcher=system:serviceaccount:example-ns:example-dispatch"
	e["BROKER_API_ACCOUNTS"] = entry
	_, err := Load(env(e))
	if err == nil {
		t.Fatal("BROKER_API_ACCOUNTS naming an unknown caller: want a refusal, got nil")
	}
	for _, want := range append([]string{"BROKER_API_ACCOUNTS", strconv.Quote("dispatcher"), strconv.Quote(entry)}, api.KnownCallers()...) {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %s", err, want)
		}
	}
}

var (
	firstIssuer  = oidc.NamedIssuer{Name: "first", URL: "https://oidc.first.example"}
	secondIssuer = oidc.NamedIssuer{Name: "second", URL: "https://oidc.second.example"}
)

func namedIssuersEnv() map[string]string {
	e := validEnv()
	e["BROKER_K8S_OIDC_ISSUER"] = firstIssuer.Name + "=" + firstIssuer.URL + "," + secondIssuer.Name + "=" + secondIssuer.URL
	e["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
	return e
}

func refusedNaming(t *testing.T, e map[string]string, want ...string) error {
	t.Helper()
	_, err := Load(env(e))
	if err == nil {
		t.Fatalf("Load = no error, want a refusal naming %q", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("Load refused with %q, want a refusal naming %q", err, w)
		}
	}
	return err
}

func podsOf(cfg Config) kubernetes.Config {
	pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
	return pods
}

// If this test fails because it is brittle, delete it.
func TestTheK8sIssuerSettingTakesNamedIssuers(t *testing.T) {
	t.Run("one bare URL loads one issuer with no name", func(t *testing.T) {
		e := validEnv()
		maps.Copy(e, map[string]string{
			"BROKER_K8S_OIDC_ISSUER":       " https://oidc.eks.example.invalid/id/EXAMPLE ",
			"BROKER_K8S_OIDC_AUDIENCE":     "agent-secrets",
			"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange",
			"BROKER_API_ACCOUNTS":          "dispatch=system:serviceaccount:example-ns:example-dispatch",
			"BROKER_SERVICE_LOGINS":        "legion-daemon=system:serviceaccount:legion-system:legion-daemon",
		})
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		pods := podsOf(cfg)
		bare := oidc.NamedIssuer{URL: "https://oidc.eks.example.invalid/id/EXAMPLE"}
		if want := []oidc.NamedIssuer{bare}; !slices.Equal(pods.Issuers, want) {
			t.Errorf("Issuers = %+v, want %+v", pods.Issuers, want)
		}
		if want := []string{"agent-secrets"}; !slices.Equal(pods.Audiences, want) {
			t.Errorf("Audiences = %q, want %q", pods.Audiences, want)
		}
		if !slices.Equal(pods.ExchangeIssuers, []oidc.NamedIssuer{bare}) || pods.ExchangeAudience != "dispatch-exchange" {
			t.Errorf("the exchange's issuers and audience = %+v and %q, want %+v and dispatch-exchange", pods.ExchangeIssuers, pods.ExchangeAudience, bare)
		}
		dispatch, _ := api.AccountFor("dispatch")
		dispatch.Issuers = []string{""}
		if want := map[identity.Account]api.Account{{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}: dispatch}; !reflect.DeepEqual(cfg.APIAccounts, want) {
			t.Errorf("APIAccounts = %+v, want %+v", cfg.APIAccounts, want)
		}
		if want := map[string]enroll.ServiceLogin{"system:serviceaccount:legion-system:legion-daemon": {Service: "legion-daemon", Issuers: []string{""}}}; !reflect.DeepEqual(cfg.ServiceLogins, want) {
			t.Errorf("ServiceLogins = %+v, want %+v", cfg.ServiceLogins, want)
		}
	})

	t.Run("two named entries load in their order", func(t *testing.T) {
		e := validEnv()
		maps.Copy(e, map[string]string{
			"BROKER_K8S_OIDC_ISSUER":       "second=https://oidc.second.example, first=https://oidc.first.example",
			"BROKER_K8S_OIDC_AUDIENCE":     "agent-secrets",
			"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange",
			"BROKER_EXCHANGE_K8S_ISSUER":   "first",
		})
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		pods := podsOf(cfg)
		if want := []oidc.NamedIssuer{secondIssuer, firstIssuer}; !slices.Equal(pods.Issuers, want) {
			t.Errorf("Issuers = %+v, want %+v", pods.Issuers, want)
		}
		if want := []oidc.NamedIssuer{firstIssuer}; !slices.Equal(pods.ExchangeIssuers, want) {
			t.Errorf("ExchangeIssuers = %+v, want the issuer BROKER_EXCHANGE_K8S_ISSUER names, %+v", pods.ExchangeIssuers, want)
		}
	})

	t.Run("the exchange's issuers load in the setting's order", func(t *testing.T) {
		e := namedIssuersEnv()
		maps.Copy(e, map[string]string{
			"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange",
			"BROKER_EXCHANGE_K8S_ISSUER":   "second, first",
		})
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if want := []oidc.NamedIssuer{secondIssuer, firstIssuer}; !slices.Equal(podsOf(cfg).ExchangeIssuers, want) {
			t.Errorf("ExchangeIssuers = %+v, want %+v", podsOf(cfg).ExchangeIssuers, want)
		}
	})

	t.Run("beside one named issuer the exchange's issuer may be left out", func(t *testing.T) {
		e := validEnv()
		maps.Copy(e, map[string]string{
			"BROKER_K8S_OIDC_ISSUER":       "first=https://oidc.first.example",
			"BROKER_K8S_OIDC_AUDIENCE":     "agent-secrets",
			"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange",
		})
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if pods := podsOf(cfg); !slices.Equal(pods.Issuers, []oidc.NamedIssuer{firstIssuer}) || !slices.Equal(pods.ExchangeIssuers, []oidc.NamedIssuer{firstIssuer}) {
			t.Errorf("Issuers = %+v and ExchangeIssuers = %+v, want %+v as both", pods.Issuers, pods.ExchangeIssuers, firstIssuer)
		}
	})

	const issuerSetting, exchangeSetting = "BROKER_K8S_OIDC_ISSUER", "BROKER_EXCHANGE_K8S_ISSUER"
	const user, secret = "madeUpIssuerUser0123", "madeUpIssuerSecret0123"
	userinfo := user + ":" + secret + "@"
	for _, c := range []struct {
		name     string
		settings map[string]string
		want     []string
	}{
		{
			name:     "a malformed entry: a name in capitals",
			settings: map[string]string{issuerSetting: "First=https://oidc.first.example,second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 1 must be <name>=<issuer URL>"},
		},
		{
			name:     "a malformed entry: an empty name",
			settings: map[string]string{issuerSetting: "=https://oidc.first.example,second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 1 must be <name>=<issuer URL>"},
		},
		{
			name:     "a malformed entry: a name longer than 64",
			settings: map[string]string{issuerSetting: strings.Repeat("a", 65) + "=https://oidc.first.example,second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 1 must be <name>=<issuer URL>"},
		},
		{
			name:     "a malformed entry: a URL that is not absolute",
			settings: map[string]string{issuerSetting: "first=oidc.first.example,second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 1 must be <name>=<issuer URL>"},
		},
		{
			name:     "a malformed entry: an empty entry",
			settings: map[string]string{issuerSetting: "first=https://oidc.first.example,,second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 2 must be <name>=<issuer URL>"},
		},
		{
			name:     "a repeated name",
			settings: map[string]string{issuerSetting: "first=https://oidc.first.example,first=https://oidc.second.example"},
			want:     []string{issuerSetting + " entries 1 and 2 give the name first to two issuers"},
		},
		{
			name:     "a repeated URL",
			settings: map[string]string{issuerSetting: "first=https://oidc.first.example,second=https://oidc.first.example"},
			want:     []string{issuerSetting + " entries 1 and 2 name one issuer URL, as first and as second"},
		},
		{
			name:     "a bare URL beside named entries",
			settings: map[string]string{issuerSetting: "https://oidc.first.example,second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 1 gives its issuer no name beside other entries"},
		},
		{
			name:     "an entry's URL holding a user name and a password",
			settings: map[string]string{issuerSetting: "first=https://oidc.first.example,second=https://" + userinfo + "oidc.second.example"},
			want:     []string{issuerSetting + " entry 2 cannot be read: it holds a user name or a password"},
		},
		{
			name:     "an entry's URL holding a token in its query",
			settings: map[string]string{issuerSetting: "first=https://oidc.first.example/?token=" + secret + ",second=https://oidc.second.example"},
			want:     []string{issuerSetting + " entry 1 cannot be read: it holds a query or a fragment"},
		},
		{
			name:     "the list without its audience",
			settings: map[string]string{"BROKER_K8S_OIDC_AUDIENCE": ""},
			want:     []string{issuerSetting, "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			name:     "the exchange's issuer left out beside two issuers",
			settings: map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange"},
			want:     []string{exchangeSetting, "first, second"},
		},
		{
			name:     "the exchange naming an issuer the list does not hold",
			settings: map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange", exchangeSetting: "third"},
			want:     []string{exchangeSetting, `"third"`, "first, second"},
		},
		{
			name:     "the exchange naming an issuer beside one bare URL",
			settings: map[string]string{issuerSetting: "https://oidc.first.example", "BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange", exchangeSetting: "first"},
			want:     []string{exchangeSetting, `"first"`},
		},
		{
			name:     "the exchange naming one issuer twice",
			settings: map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange", exchangeSetting: "first,second,first"},
			want:     []string{exchangeSetting, `"first"`, "twice"},
		},
		{
			name:     "the exchange naming an empty name",
			settings: map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange", exchangeSetting: "first,,second"},
			want:     []string{exchangeSetting, `"first,,second"`},
		},
		{
			name:     "the exchange's issuer set without the exchange's audience",
			settings: map[string]string{exchangeSetting: "first"},
			want:     []string{exchangeSetting, "BROKER_EXCHANGE_K8S_AUDIENCE"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := namedIssuersEnv()
			maps.Copy(e, c.settings)
			err := refusedNaming(t, e, c.want...)
			if strings.Contains(err.Error(), "oidc.") || strings.Contains(err.Error(), "madeUp") {
				t.Fatalf("Load refused with %q, which quotes the setting's value", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAccountEntryNamesItsIssuers(t *testing.T) {
	const (
		dispatchSubject = "system:serviceaccount:example-ns:example-dispatch"
		daemonSubject   = "system:serviceaccount:legion-system:legion-daemon"
		workerSubject   = "system:serviceaccount:example-ns:example-worker"
		readerEntry     = "system:serviceaccount:example-ns:example-reader=example-reader=example-reader-session"
		viewerSubject   = "system:serviceaccount:example-ns:example-viewer"
		auditorSubject  = "system:serviceaccount:example-ns:example-auditor"
		exchangeSetting = "BROKER_EXCHANGE_K8S_ISSUER"
	)
	exchangeTaking := func(names string) func() map[string]string {
		return func() map[string]string {
			e := namedIssuersEnv()
			e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch-exchange"
			e[exchangeSetting] = names
			return e
		}
	}
	dispatchWith := func(issuers ...string) api.Account {
		account, _ := api.AccountFor("dispatch")
		account.Issuers = issuers
		return account
	}
	pod := func(subject string) identity.Account {
		return identity.Account{Kind: kubernetes.Kind, Address: subject}
	}

	googleWithIssuers := func() map[string]string {
		e := validVMEnv()
		e["BROKER_K8S_OIDC_ISSUER"] = namedIssuersEnv()["BROKER_K8S_OIDC_ISSUER"]
		e["BROKER_K8S_OIDC_AUDIENCE"] = "agent-secrets"
		return e
	}

	natsUser, natsAccount, natsCurve, _ := natsSeeds(t)
	natsGoogleOnly := func() map[string]string {
		e := validEnv()
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
		e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "fixture-listener"
		e["BROKER_NATS_SEED_FILE"] = natsUser
		e["BROKER_NATS_ISSUER_SEED_FILE"] = natsAccount
		e["BROKER_NATS_XKEY_SEED_FILE"] = natsCurve
		e["BROKER_NATS_GOOGLE_AUDIENCE"] = "envoy-nats-google"
		return e
	}

	t.Run("an entry that names no issuer takes the first", func(t *testing.T) {
		e := namedIssuersEnv()
		e["BROKER_API_ACCOUNTS"] = "dispatch=" + dispatchSubject
		e["BROKER_SERVICE_LOGINS"] = "legion-daemon=" + daemonSubject
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if want := map[identity.Account]api.Account{pod(dispatchSubject): dispatchWith("first")}; !reflect.DeepEqual(cfg.APIAccounts, want) {
			t.Errorf("APIAccounts = %+v, want %+v", cfg.APIAccounts, want)
		}
		if want := map[string]enroll.ServiceLogin{daemonSubject: {Service: "legion-daemon", Issuers: []string{"first"}}}; !reflect.DeepEqual(cfg.ServiceLogins, want) {
			t.Errorf("ServiceLogins = %+v, want %+v", cfg.ServiceLogins, want)
		}
	})

	t.Run("an entry names its issuers in its order and a Google entry none", func(t *testing.T) {
		e := googleWithIssuers()
		e["BROKER_API_ACCOUNTS"] = "dispatch=" + dispatchSubject + "=second,first listener=google:" + exampleListenerAccount
		e["BROKER_SERVICE_LOGINS"] = "legion-daemon=" + daemonSubject + "=second"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		listener, _ := api.AccountFor("listener")
		want := map[identity.Account]api.Account{
			pod(dispatchSubject): dispatchWith("second", "first"),
			{Kind: google.Kind, Address: exampleListenerAccount}: listener,
		}
		if !reflect.DeepEqual(cfg.APIAccounts, want) {
			t.Errorf("APIAccounts = %+v, want %+v, the Google caller naming no issuer", cfg.APIAccounts, want)
		}
		if want := map[string]enroll.ServiceLogin{daemonSubject: {Service: "legion-daemon", Issuers: []string{"second"}}}; !reflect.DeepEqual(cfg.ServiceLogins, want) {
			t.Errorf("ServiceLogins = %+v, want %+v", cfg.ServiceLogins, want)
		}
	})

	t.Run("an exchange entry names its issuers after its session slot", func(t *testing.T) {
		e := exchangeTaking("first,second")()
		e["BROKER_EXCHANGE_ACCOUNTS"] = workerSubject + "=ACME=ada@example.com " +
			daemonSubject + "=ACME=ada@example.com=legion-daemon:ACME=1=second,first " +
			dispatchSubject + "=ACME=ada@example.com==second"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.AccountEntry{
			{Account: workerSubject, Project: "ACME", Person: "ada@example.com", Issuers: []string{"first"}},
			{Account: daemonSubject, Project: "ACME", Person: "ada@example.com", Session: "legion-daemon:ACME=1", Issuers: []string{"second", "first"}},
			{Account: dispatchSubject, Project: "ACME", Person: "ada@example.com", Issuers: []string{"second"}},
		}
		if got := podsOf(cfg).Accounts; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's accounts = %+v, want %+v", got, want)
		}
	})

	t.Run("an exchange entry's issuers after an empty session load, and a session of other text stays a session", func(t *testing.T) {
		e := exchangeTaking("first,second")()
		e["BROKER_EXCHANGE_ACCOUNTS"] = workerSubject + "=ACME=ada@example.com==first,second " +
			daemonSubject + "=ACME=ada@example.com=first,example-session"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.AccountEntry{
			{Account: workerSubject, Project: "ACME", Person: "ada@example.com", Issuers: []string{"first", "second"}},
			{Account: daemonSubject, Project: "ACME", Person: "ada@example.com", Session: "first,example-session", Issuers: []string{"first"}},
		}
		if got := podsOf(cfg).Accounts; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's accounts = %+v, want %+v", got, want)
		}
	})

	t.Run("an exchange entry naming no project and no session names its issuers", func(t *testing.T) {
		e := exchangeTaking("first,second")()
		e["BROKER_EXCHANGE_ACCOUNTS"] = workerSubject + "==ada@example.com==first,second"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.AccountEntry{{Account: workerSubject, Project: "", Person: "ada@example.com", Issuers: []string{"first", "second"}}}
		if got := podsOf(cfg).Accounts; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's accounts = %+v, want %+v", got, want)
		}
	})

	t.Run("beside one bare URL an exchange session of issuer-like names stays a session", func(t *testing.T) {
		e := withExchange()
		e["BROKER_EXCHANGE_ACCOUNTS"] = workerSubject + "=ACME=ada@example.com=first,second"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.AccountEntry{{Account: workerSubject, Project: "ACME", Person: "ada@example.com", Session: "first,second", Issuers: []string{""}}}
		if got := podsOf(cfg).Accounts; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's accounts = %+v, want %+v", got, want)
		}
	})

	t.Run("beside one bare URL an exchange, read or job session holding = keeps it whole", func(t *testing.T) {
		e := withExchange()
		e["BROKER_EXCHANGE_ACCOUNTS"] = workerSubject + "=EXAMPLE=ada@example.com=example-session:EXAMPLE=1"
		e["BROKER_EXCHANGE_READ_ACCOUNTS"] = viewerSubject + "=example-viewer=example-viewer=1"
		e["BROKER_EXCHANGE_JOB_ACCOUNTS"] = jobAccount + "=EXAMPLE=example-job:EXAMPLE=1"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		wantAccounts := []kubernetes.AccountEntry{
			{Account: workerSubject, Project: "EXAMPLE", Person: "ada@example.com", Session: "example-session:EXAMPLE=1", Issuers: []string{""}},
			{Account: jobAccount, Job: jobList(t, "EXAMPLE"), Session: "example-job:EXAMPLE=1", Issuers: []string{""}},
		}
		if got := podsOf(cfg).Accounts; !reflect.DeepEqual(got, wantAccounts) {
			t.Errorf("the exchange's accounts = %+v, want %+v", got, wantAccounts)
		}
		wantReads := []kubernetes.ReadEntry{
			{Account: viewerSubject, Service: "example-viewer", Session: "example-viewer=1", Issuers: []string{""}},
		}
		if got := podsOf(cfg).Reads; !reflect.DeepEqual(got, wantReads) {
			t.Errorf("the exchange's read entries = %+v, want %+v", got, wantReads)
		}
	})

	t.Run("a read entry names its issuers after its session, and one naming none takes the first alone while the exchange takes two", func(t *testing.T) {
		e := exchangeTaking("first,second")()
		e["BROKER_EXCHANGE_READ_ACCOUNTS"] = readerEntry + " " +
			viewerSubject + "=example-viewer=example-viewer-session=second " +
			auditorSubject + "=example-auditor=example-auditor:EXAMPLE=1=second,first"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.ReadEntry{
			{Account: "system:serviceaccount:example-ns:example-reader", Service: "example-reader", Session: "example-reader-session", Issuers: []string{"first"}},
			{Account: viewerSubject, Service: "example-viewer", Session: "example-viewer-session", Issuers: []string{"second"}},
			{Account: auditorSubject, Service: "example-auditor", Session: "example-auditor:EXAMPLE=1", Issuers: []string{"second", "first"}},
		}
		if got := podsOf(cfg).Reads; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's read entries = %+v, want %+v", got, want)
		}
	})

	t.Run("a read entry naming the second issuer alone loads while the exchange leaves out the first", func(t *testing.T) {
		e := exchangeTaking("second")()
		e["BROKER_EXCHANGE_READ_ACCOUNTS"] = viewerSubject + "=example-viewer=example-viewer-session=second"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.ReadEntry{{Account: viewerSubject, Service: "example-viewer", Session: "example-viewer-session", Issuers: []string{"second"}}}
		if got := podsOf(cfg).Reads; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's read entries = %+v, want %+v", got, want)
		}
	})

	t.Run("a job entry names its issuers after its session slot, and one naming none takes the first alone", func(t *testing.T) {
		e := exchangeTaking("first,second")()
		e["BROKER_EXCHANGE_JOB_ACCOUNTS"] = jobAccount + "=ACME " +
			workerSubject + "=public,PRIVA==second,first " +
			daemonSubject + "=ACME=example-job:ACME=1=second " +
			viewerSubject + "=public=example-probe>example-probe:sender=1=second"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := []kubernetes.AccountEntry{
			{Account: jobAccount, Job: jobList(t, "ACME"), Issuers: []string{"first"}},
			{Account: workerSubject, Job: jobList(t, "public,PRIVA"), Issuers: []string{"second", "first"}},
			{Account: daemonSubject, Job: jobList(t, "ACME"), Session: "example-job:ACME=1", Issuers: []string{"second"}},
			{Account: viewerSubject, Job: jobList(t, "public"), Session: "example-probe>example-probe:sender=1", Issuers: []string{"second"}},
		}
		if got := podsOf(cfg).Accounts; !reflect.DeepEqual(got, want) {
			t.Errorf("the exchange's job entries = %+v, want %+v", got, want)
		}
	})

	for _, c := range []struct {
		name    string
		base    func() map[string]string
		setting string
		entry   string
		want    []string
	}{
		{"BROKER_API_ACCOUNTS: an issuer the list does not hold", namedIssuersEnv, "BROKER_API_ACCOUNTS", "dispatch=" + dispatchSubject + "=third", []string{`"third"`, "first, second"}},
		{"BROKER_SERVICE_LOGINS: an issuer the list does not hold", namedIssuersEnv, "BROKER_SERVICE_LOGINS", "legion-daemon=" + daemonSubject + "=third", []string{`"third"`, "first, second"}},
		{"BROKER_API_ACCOUNTS: one issuer twice", namedIssuersEnv, "BROKER_API_ACCOUNTS", "dispatch=" + dispatchSubject + "=first,second,first", []string{`"first"`}},
		{"BROKER_SERVICE_LOGINS: one issuer twice", namedIssuersEnv, "BROKER_SERVICE_LOGINS", "legion-daemon=" + daemonSubject + "=second,second", []string{`"second"`}},
		{"BROKER_API_ACCOUNTS: an entry ending in = with no name", namedIssuersEnv, "BROKER_API_ACCOUNTS", "dispatch=" + dispatchSubject + "=", nil},
		{"BROKER_SERVICE_LOGINS: an entry ending in = with no name", namedIssuersEnv, "BROKER_SERVICE_LOGINS", "legion-daemon=" + daemonSubject + "=", nil},
		{"BROKER_API_ACCOUNTS: an issuer name on a google: entry", googleWithIssuers, "BROKER_API_ACCOUNTS", "listener=google:" + exampleListenerAccount + "=first", []string{"Google"}},
		{"BROKER_API_ACCOUNTS: an issuer name beside one bare URL", withK8sIssuer, "BROKER_API_ACCOUNTS", "dispatch=" + dispatchSubject + "=first", []string{"BROKER_K8S_OIDC_ISSUER", "bare"}},
		{"BROKER_SERVICE_LOGINS: an issuer name beside one bare URL", withK8sIssuer, "BROKER_SERVICE_LOGINS", "legion-daemon=" + daemonSubject + "=first", []string{"BROKER_K8S_OIDC_ISSUER", "bare"}},
		{"BROKER_API_ACCOUNTS: an issuer name while BROKER_K8S_OIDC_ISSUER is unset", validEnv, "BROKER_API_ACCOUNTS", "dispatch=" + dispatchSubject + "=first", []string{"BROKER_K8S_OIDC_ISSUER", "unset"}},
		{"BROKER_NATS_SERVICES: an issuer name while BROKER_K8S_OIDC_ISSUER is unset", natsGoogleOnly, "BROKER_NATS_SERVICES", "listener/host-a/*=system:serviceaccount:envoy:host-a=cluster-a", []string{"BROKER_K8S_OIDC_ISSUER", "unset"}},
		{"BROKER_SERVICES: an entry names no issuer", namedIssuersEnv, "BROKER_SERVICES", "legion-daemon=system:serviceaccount:legion:legion-worker=first", nil},
		{"BROKER_EXCHANGE_ACCOUNTS: an issuer the list does not hold", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com==third", []string{`"third"`, exchangeSetting}},
		{"BROKER_EXCHANGE_ACCOUNTS: an issuer BROKER_EXCHANGE_K8S_ISSUER does not name", exchangeTaking("first"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com==second", []string{`"second"`, exchangeSetting}},
		{"BROKER_EXCHANGE_ACCOUNTS: one issuer twice", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com=example-session=first,first", []string{`"first"`, "twice", exchangeSetting}},
		{"BROKER_EXCHANGE_ACCOUNTS: an entry ending in = with no name", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com=example-session=", nil},
		{"BROKER_EXCHANGE_ACCOUNTS: an entry naming none while the exchange leaves out the first issuer", exchangeTaking("second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com", []string{`"first"`, exchangeSetting}},
		{"BROKER_EXCHANGE_ACCOUNTS: a fixed session holding = with no issuer field", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com=legion-daemon:EXAMPLE=1", []string{"<session>=<issuer name>"}},
		{"BROKER_EXCHANGE_ACCOUNTS: issuer names as the session of an entry with no issuer field", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com=first,second", []string{`reads "first,second"`, "as its session", "<service account>=<project>=<person>==<issuer names>"}},
		{"BROKER_EXCHANGE_ACCOUNTS: one issuer name as the session of an entry with no issuer field", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "=ACME=ada@example.com=second", []string{`reads "second"`, "as its session", "<service account>=<project>=<person>==<issuer names>"}},
		{"BROKER_EXCHANGE_ACCOUNTS: issuer names as the session of an entry naming no project", exchangeTaking("first,second"), "BROKER_EXCHANGE_ACCOUNTS", workerSubject + "==ada@example.com=first,second", []string{`reads "first,second"`, "as its session", "<service account>=<project>=<person>==<issuer names>"}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: an entry while the exchange leaves out the first issuer", exchangeTaking("second"), "BROKER_EXCHANGE_READ_ACCOUNTS", readerEntry, []string{`"first"`, exchangeSetting}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: an issuer the list does not hold", exchangeTaking("first,second"), "BROKER_EXCHANGE_READ_ACCOUNTS", readerEntry + "=third", []string{`"third"`, exchangeSetting}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: an issuer BROKER_EXCHANGE_K8S_ISSUER does not name", exchangeTaking("first"), "BROKER_EXCHANGE_READ_ACCOUNTS", readerEntry + "=second", []string{`"second"`, exchangeSetting}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: one issuer twice", exchangeTaking("first,second"), "BROKER_EXCHANGE_READ_ACCOUNTS", readerEntry + "=second,second", []string{`"second"`, "twice", exchangeSetting}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: an entry ending in = with no name", exchangeTaking("first,second"), "BROKER_EXCHANGE_READ_ACCOUNTS", readerEntry + "=", []string{"fourth"}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: an issuer field with no session before it", exchangeTaking("first,second"), "BROKER_EXCHANGE_READ_ACCOUNTS", viewerSubject + "=example-viewer==second", []string{"<session>"}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS: a session holding = with no issuer field", exchangeTaking("first,second"), "BROKER_EXCHANGE_READ_ACCOUNTS", viewerSubject + "=example-viewer=example-viewer=1", []string{"<service account>=<service>=<session>=<issuer name>"}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: an issuer the list does not hold", exchangeTaking("first,second"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=ACME==third", []string{`"third"`, exchangeSetting}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: an issuer BROKER_EXCHANGE_K8S_ISSUER does not name", exchangeTaking("first"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=ACME==second", []string{`"second"`, exchangeSetting}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: one issuer twice", exchangeTaking("first,second"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=ACME==second,second", []string{`"second"`, "twice", exchangeSetting}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: an entry naming none while the exchange leaves out the first issuer", exchangeTaking("second"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=ACME", []string{`"first"`, exchangeSetting}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: an entry ending in = with no name", exchangeTaking("first,second"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=ACME=example-job=", []string{"fourth"}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: a fixed session holding = with no issuer field", exchangeTaking("first,second"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=ACME=example-job:ACME=1", []string{"<service account>=<projects>=<session>=<issuer name>"}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS: issuer names as the session of an entry with no issuer field", exchangeTaking("first,second"), "BROKER_EXCHANGE_JOB_ACCOUNTS", jobAccount + "=public,PRIVA=first,second", []string{`reads "first,second"`, "as its session", "<service account>=<projects>==<issuer names>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := c.base()
			e[c.setting] = c.entry
			refusedNaming(t, e, append([]string{c.setting, strconv.Quote(c.entry)}, c.want...)...)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheAccessTokenLifetime(t *testing.T) {
	e := validEnv()
	e["BROKER_ACCESS_TOKEN_SECONDS"] = "30"
	cfg, err := Load(env(e))
	if err != nil || cfg.AccessTokenSeconds != 30 {
		t.Fatalf("Load(BROKER_ACCESS_TOKEN_SECONDS=30) = (%d, %v), want 30", cfg.AccessTokenSeconds, err)
	}
	for _, bad := range []string{"0", "3601", "fifteen", "-1", "900.0"} {
		e := validEnv()
		e["BROKER_ACCESS_TOKEN_SECONDS"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_ACCESS_TOKEN_SECONDS") {
			t.Errorf("BROKER_ACCESS_TOKEN_SECONDS = %q: err = %v, want a refusal naming the variable", bad, err)
		}
	}
}

const (
	jobAccount  = "system:serviceaccount:example-ns:example-job"
	jobWorkflow = "example-org/example-repo=.github/workflows/sweep.yaml=refs/heads/main"
	secondFleet = "second-fleet@example-project.iam.gserviceaccount.com"
)

func jobPodEnv() map[string]string {
	e := withK8sIssuer()
	e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch-exchange"
	return e
}

func jobWorkflowEnv() map[string]string {
	e := validEnv()
	e["BROKER_EXCHANGE_GITHUB_ISSUER"] = "https://token.actions.githubusercontent.com"
	e["BROKER_EXCHANGE_GITHUB_AUDIENCE"] = "dispatch-exchange"
	return e
}

func jobFleetEnv() map[string]string {
	e := validVMEnv()
	e["BROKER_VM_SERVICES"] += " example-other=" + secondFleet
	return e
}

func jobList(t *testing.T, text string) exchange.JobProjects {
	t.Helper()
	job, err := exchange.ParseJobProjects(text)
	if err != nil {
		t.Fatalf("exchange.ParseJobProjects(%q): %v", text, err)
	}
	return job
}

// If this test fails because it is brittle, delete it.
func TestLoadReadsTheJobSettings(t *testing.T) {
	const sweeper = "system:serviceaccount:example-ns:example-sweeper"
	for _, row := range []struct {
		setting string
		env     func() map[string]string
		value   string
		got     func(Config) any
		want    func(t *testing.T) any
	}{
		{
			setting: "BROKER_EXCHANGE_JOB_ACCOUNTS",
			env:     jobPodEnv,
			value:   jobAccount + "=EXAMPLE=example-job:EXAMPLE=1\n " + sweeper + "=public,PRIVB,PRIVA",
			got: func(cfg Config) any {
				pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
				return pods.Accounts
			},
			want: func(t *testing.T) any {
				return []kubernetes.AccountEntry{
					{Account: jobAccount, Job: jobList(t, "EXAMPLE"), Session: "example-job:EXAMPLE=1", Issuers: []string{""}},
					{Account: sweeper, Job: jobList(t, "public,PRIVA,PRIVB"), Issuers: []string{""}},
				}
			},
		},
		{
			setting: "BROKER_EXCHANGE_JOB_WORKFLOWS",
			env:     jobWorkflowEnv,
			value:   jobWorkflow + "=public=sweep=1\texample-org/example-repo=.github/workflows/triage.yaml=refs/heads/main=ACME",
			got: func(cfg Config) any {
				runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
				return runs.Workflows
			},
			want: func(t *testing.T) any {
				return []github.WorkflowEntry{
					{Repository: "example-org/example-repo", Workflow: ".github/workflows/sweep.yaml", Ref: "refs/heads/main", Job: jobList(t, "public"), Session: "sweep=1"},
					{Repository: "example-org/example-repo", Workflow: ".github/workflows/triage.yaml", Ref: "refs/heads/main", Job: jobList(t, "ACME")},
				}
			},
		},
		{
			setting: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS",
			env:     jobFleetEnv,
			value:   exampleVMServiceAccount + "=EXAMPLE=example-fleet-job " + secondFleet + "=public,PRIVA",
			got: func(cfg Config) any {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				return machines.Machines
			},
			want: func(t *testing.T) any {
				return []google.GoogleEntry{
					{
						Account: exampleVMServiceAccount, Service: "example-service",
						CloudProject: "example-project", Instance: "example-vm-*",
						Job: jobList(t, "EXAMPLE"), Session: "example-fleet-job",
					},
					{Account: secondFleet, Service: "example-other", Job: jobList(t, "public,PRIVA")},
				}
			},
		},
	} {
		t.Run(row.setting, func(t *testing.T) {
			e := row.env()
			e[row.setting] = row.value
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatalf("Load(%s=%q): %v", row.setting, row.value, err)
			}
			if got, want := row.got(cfg), row.want(t); !reflect.DeepEqual(got, want) {
				t.Fatalf("Load(%s=%q) read %+v, want %+v", row.setting, row.value, got, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAJobEntryItCannotServe(t *testing.T) {
	type refusal struct {
		name, value string
		entry       string
		says        string
	}
	seventeen := "public"
	for i := range 17 {
		seventeen += ",P" + strconv.Itoa(10+i)
	}
	projectRefusals := func(prefix string) []refusal {
		return []refusal{
			{name: "seventeen private projects", value: prefix + seventeen, says: "17 private projects are named"},
			{name: "a key that is no project key", value: prefix + "acme", says: strconv.Quote("acme") + " is not a project key"},
			{name: "public after a key", value: prefix + "ACME,public", says: "public comes first"},
			{name: "two keys without public", value: prefix + "ACME,OTHER", says: "2 projects are named without public first"},
		}
	}
	for _, setting := range []struct {
		name string
		env  func() map[string]string
		rows []refusal
	}{
		{
			name: "BROKER_EXCHANGE_JOB_ACCOUNTS",
			env:  jobPodEnv,
			rows: append([]refusal{
				{name: "an entry with no =", value: jobAccount, says: "must be <service account>=<projects>[=<session>] entries"},
				{name: "a blank account", value: "=EXAMPLE", says: "must be <service account>=<projects>[=<session>] entries"},
				{name: "an account that is no ServiceAccount subject", value: "example-job=EXAMPLE", says: "must name system:serviceaccount:<namespace>:<name> accounts"},
				{name: "a namespace's default account", value: "system:serviceaccount:example-ns:default=EXAMPLE", says: "names a namespace's default service account"},
				{name: "an account named twice", value: jobAccount + "=EXAMPLE " + jobAccount + "=public", entry: jobAccount + "=public", says: "names the service account " + jobAccount + " twice"},
			}, projectRefusals(jobAccount+"=")...),
		},
		{
			name: "BROKER_EXCHANGE_JOB_WORKFLOWS",
			env:  jobWorkflowEnv,
			rows: append([]refusal{
				{name: "an entry of three fields", value: "example-org/example-repo=.github/workflows/sweep.yaml=EXAMPLE", says: "must be <repository>=<workflow path>=<ref>=<projects>[=<session>] entries"},
				{name: "a blank ref", value: "example-org/example-repo=.github/workflows/sweep.yaml==EXAMPLE", says: "must be <repository>=<workflow path>=<ref>=<projects>[=<session>] entries"},
				{name: "a workflow named twice", value: jobWorkflow + "=EXAMPLE " + jobWorkflow + "=public", entry: jobWorkflow + "=public", says: "names the workflow " + jobWorkflow + " twice"},
			}, projectRefusals(jobWorkflow+"=")...),
		},
		{
			name: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS",
			env:  jobFleetEnv,
			rows: append([]refusal{
				{name: "an entry with no =", value: exampleVMServiceAccount, says: "must be <service account email>=<projects>[=<session>] entries"},
				{name: "a blank account", value: "=EXAMPLE", says: "must be <service account email>=<projects>[=<session>] entries"},
				{name: "a project's default account", value: "123456789-compute@developer.gserviceaccount.com=EXAMPLE", says: "names a project's default service account"},
				{name: "an account named twice", value: exampleVMServiceAccount + "=EXAMPLE " + exampleVMServiceAccount + "=public", entry: exampleVMServiceAccount + "=public", says: "names the service account " + exampleVMServiceAccount + " twice"},
			}, projectRefusals(exampleVMServiceAccount+"=")...),
		},
	} {
		for _, row := range setting.rows {
			t.Run(setting.name+"/"+row.name, func(t *testing.T) {
				e := setting.env()
				e[setting.name] = row.value
				cfg, err := Load(env(e))
				if err == nil {
					pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
					runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
					machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
					t.Fatalf("Load(%s=%q) loaded, the exchange accounts = %+v, the exchange workflows = %+v, the machines = %+v; want a refusal", setting.name, row.value, pods.Accounts, runs.Workflows, machines.Machines)
				}
				entry := row.entry
				if entry == "" {
					entry = row.value
				}
				for _, want := range []string{setting.name, strconv.Quote(entry), row.says} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("Load(%s=%q): refusal %q does not say %s", setting.name, row.value, err, want)
					}
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAnIdentityAJobSettingAndAPersonSettingBothName(t *testing.T) {
	for _, row := range []struct {
		name          string
		env           func() map[string]string
		other, value  string
		job, jobValue string
		identity      string
		says          string
	}{
		{
			name:  "a pod's account in BROKER_EXCHANGE_ACCOUNTS",
			env:   jobPodEnv,
			other: "BROKER_EXCHANGE_ACCOUNTS", value: jobAccount + "=EXAMPLE=ada@example.com",
			job: "BROKER_EXCHANGE_JOB_ACCOUNTS", jobValue: jobAccount + "=EXAMPLE",
			identity: jobAccount,
		},
		{
			name:  "a pod's account in BROKER_EXCHANGE_ACCOUNTS naming neither a person nor a project",
			env:   jobPodEnv,
			other: "BROKER_EXCHANGE_ACCOUNTS", value: jobAccount + "==",
			job: "BROKER_EXCHANGE_JOB_ACCOUNTS", jobValue: jobAccount + "=EXAMPLE",
			identity: jobAccount,
			says:     "one account mints one kind of token, and only a job's names the account as its service and carries projects",
		},
		{
			name:  "a pod's account in BROKER_EXCHANGE_READ_ACCOUNTS",
			env:   jobPodEnv,
			other: "BROKER_EXCHANGE_READ_ACCOUNTS", value: jobAccount + "=example-reader=example-reader-session",
			job: "BROKER_EXCHANGE_JOB_ACCOUNTS", jobValue: jobAccount + "=public",
			identity: jobAccount,
		},
		{
			name:  "a workflow in BROKER_EXCHANGE_WORKFLOWS",
			env:   jobWorkflowEnv,
			other: "BROKER_EXCHANGE_WORKFLOWS", value: jobWorkflow + "=EXAMPLE=ada@example.com",
			job: "BROKER_EXCHANGE_JOB_WORKFLOWS", jobValue: jobWorkflow + "=EXAMPLE",
			identity: jobWorkflow,
		},
		{
			name:  "a Google account in BROKER_VM_EXCHANGE_ACCOUNTS",
			env:   jobFleetEnv,
			other: "BROKER_VM_EXCHANGE_ACCOUNTS", value: exampleVMServiceAccount + "=EXAMPLE=ada@example.com",
			job: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", jobValue: exampleVMServiceAccount + "=EXAMPLE",
			identity: exampleVMServiceAccount,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, alone := range []struct{ setting, value string }{{row.other, row.value}, {row.job, row.jobValue}} {
				e := row.env()
				e[alone.setting] = alone.value
				if _, err := Load(env(e)); err != nil {
					t.Fatalf("Load(%s=%q) alone: %v; want it to load, so that the refusal below is the pair's", alone.setting, alone.value, err)
				}
			}
			e := row.env()
			e[row.other] = row.value
			e[row.job] = row.jobValue
			_, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load(%s=%q, %s=%q) loaded; want a refusal naming both settings", row.other, row.value, row.job, row.jobValue)
			}
			for _, want := range []string{row.other, row.job, row.identity} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s, %s): refusal %q does not name %s", row.other, row.job, err, want)
				}
			}
			if row.says != "" && !strings.Contains(err.Error(), row.says) {
				t.Errorf("Load(%s, %s): refusal %q does not say %s", row.other, row.job, err, row.says)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAJobSettingWithoutItsIssuer(t *testing.T) {
	for _, row := range []struct {
		name, setting, value string
		env                  func() map[string]string
		names                []string
	}{
		{
			name:    "a pod's account without the exchange audience",
			setting: "BROKER_EXCHANGE_JOB_ACCOUNTS", value: jobAccount + "=EXAMPLE",
			env:   withK8sIssuer,
			names: []string{"BROKER_EXCHANGE_K8S_AUDIENCE"},
		},
		{
			name:    "a workflow without GitHub's issuer",
			setting: "BROKER_EXCHANGE_JOB_WORKFLOWS", value: jobWorkflow + "=EXAMPLE",
			env:   validEnv,
			names: []string{"BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE"},
		},
		{
			name:    "a Google account without the Google audience",
			setting: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", value: exampleVMServiceAccount + "=EXAMPLE",
			env:   validEnv,
			names: []string{"BROKER_GOOGLE_OIDC_AUDIENCE"},
		},
		{
			name:    "a Google account BROKER_VM_SERVICES does not list",
			setting: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", value: secondFleet + "=EXAMPLE",
			env:   validVMEnv,
			names: []string{"BROKER_VM_SERVICES", secondFleet},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := row.env()
			e[row.setting] = row.value
			_, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load(%s=%q) loaded; want a refusal naming %v", row.setting, row.value, row.names)
			}
			for _, want := range append([]string{row.setting}, row.names...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s=%q): refusal %q does not name %s", row.setting, row.value, err, want)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPrivateProjectOnlyInItsPodsParsesTheSetting(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if keys := cfg.PrivateProjects.Keys(); keys != nil {
		t.Fatalf("PrivateProjects.Keys() = %q, want nil when BROKER_PRIVATE_PROJECTS is unset", keys)
	}
	e := validEnv()
	e["BROKER_PRIVATE_PROJECTS"] = " PRIV\n\tACME "
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatalf("BROKER_PRIVATE_PROJECTS naming two project keys: %v", err)
	}
	if got, want := cfg.PrivateProjects.Keys(), []string{"ACME", "PRIV"}; !slices.Equal(got, want) {
		t.Fatalf("PrivateProjects.Keys() = %q, want %q", got, want)
	}
	if !cfg.PrivateProjects.Has("PRIV") || cfg.PrivateProjects.Has("OTHER") {
		t.Fatalf("PrivateProjects.Has: PRIV %v, OTHER %v, want true and false", cfg.PrivateProjects.Has("PRIV"), cfg.PrivateProjects.Has("OTHER"))
	}
	for _, c := range []struct{ setting, key string }{
		{"PRIV priv", strconv.Quote("priv")},
		{"PRIV AC-ME", strconv.Quote("AC-ME")},
		{"ACME PRIV ACME", "ACME"},
	} {
		e := validEnv()
		e["BROKER_PRIVATE_PROJECTS"] = c.setting
		cfg, err := Load(env(e))
		if err == nil {
			t.Errorf("BROKER_PRIVATE_PROJECTS = %q loaded PrivateProjects %q, want a refusal", c.setting, cfg.PrivateProjects.Keys())
			continue
		}
		if !strings.Contains(err.Error(), "BROKER_PRIVATE_PROJECTS") || !strings.Contains(err.Error(), c.key) {
			t.Errorf("BROKER_PRIVATE_PROJECTS = %q: err = %v, want a refusal naming the setting and %s", c.setting, err, c.key)
		}
	}
}

var signInSettings = []string{"BROKER_SIGNIN_ISSUER", "BROKER_SIGNIN_CLIENT_ID", "BROKER_SIGNIN_CLIENT_SECRET_FILE", "BROKER_SIGNIN_DOMAIN"}

func TestLoadReadsTheSignInClient(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	want := approval.SignIn{Issuer: "https://accounts.example.com", ClientID: "broker-client", ClientSecret: signInSecret, Domain: "example.com", SessionLifetime: 86400 * time.Second}
	if cfg.SignIn != want || cfg.PolicyConfiguration.SignInOff {
		t.Fatalf("SignIn = %+v, SignInOff = %v; want %+v with sign-in on", cfg.SignIn, cfg.PolicyConfiguration.SignInOff, want)
	}
	e := validEnv()
	e["BROKER_SIGNIN_SESSION_SECONDS"] = "600"
	if cfg, err := Load(env(e)); err != nil || cfg.SignIn.SessionLifetime != 10*time.Minute {
		t.Fatalf("Load(BROKER_SIGNIN_SESSION_SECONDS=600) = (%+v, %v), want a 10-minute session", cfg.SignIn, err)
	}
	for _, issuer := range []string{"http://127.0.0.1:5556", "http://localhost:5556/dex", "http://[::1]:5556"} {
		e := validEnv()
		e["BROKER_SIGNIN_ISSUER"] = issuer
		if cfg, err := Load(env(e)); err != nil || cfg.SignIn.Issuer != issuer {
			t.Errorf("Load(BROKER_SIGNIN_ISSUER=%q) = (%+v, %v), want that issuer", issuer, cfg.SignIn, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAnIncompleteSignIn(t *testing.T) {
	for mask := 0; mask < 1<<len(signInSettings)-1; mask++ {
		e := validEnv()
		var missing []string
		for i, name := range signInSettings {
			if mask&(1<<i) == 0 {
				delete(e, name)
				missing = append(missing, name)
			}
		}
		_, err := Load(env(e))
		if err == nil {
			t.Errorf("Load without %v = nil error, want a refusal naming them", missing)
			continue
		}
		_, named, _ := strings.Cut(err.Error(), "missing ")
		if named != strings.Join(missing, ", ") {
			t.Errorf("Load without %v = %v, want a refusal naming exactly those as missing", missing, err)
		}
		if strings.Contains(err.Error(), signInSecret) {
			t.Errorf("Load without %v = %v, which carries the client secret", missing, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesASignInSessionOutOfRange(t *testing.T) {
	for _, bad := range []string{"86401", "0", "-1", "a day"} {
		e := validEnv()
		e["BROKER_SIGNIN_SESSION_SECONDS"] = bad
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SIGNIN_SESSION_SECONDS") || strings.Contains(err.Error(), signInSecret) {
			t.Errorf("BROKER_SIGNIN_SESSION_SECONDS = %q: err = %v, want a refusal naming the variable", bad, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAnUnusableSignInSecretFile(t *testing.T) {
	dir := t.TempDir()
	blank := dir + "/blank"
	if err := os.WriteFile(blank, []byte(" \n\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"absent": dir + "/absent", "a directory": dir, "blank": blank} {
		e := validEnv()
		e["BROKER_SIGNIN_CLIENT_SECRET_FILE"] = path
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SIGNIN_CLIENT_SECRET_FILE") {
			t.Errorf("a secret file that is %s: err = %v, want a refusal naming BROKER_SIGNIN_CLIENT_SECRET_FILE", name, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesThePlainSignInSecret(t *testing.T) {
	noFile := validEnv()
	delete(noFile, "BROKER_SIGNIN_CLIENT_SECRET_FILE")
	for name, e := range map[string]map[string]string{"with the file": validEnv(), "without the file": noFile} {
		e["BROKER_SIGNIN_CLIENT_SECRET"] = signInSecret
		_, err := Load(env(e))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER_SIGNIN_CLIENT_SECRET ") || !strings.Contains(err.Error(), "BROKER_SIGNIN_CLIENT_SECRET_FILE") || strings.Contains(err.Error(), signInSecret) {
			t.Errorf("BROKER_SIGNIN_CLIENT_SECRET %s: err = %v, want a refusal naming it and BROKER_SIGNIN_CLIENT_SECRET_FILE, without its value", name, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesASignInIssuerThatIsNotHTTPS(t *testing.T) {
	for _, bad := range []string{"http://accounts.example.com", "http://10.0.0.1:5556", "http://127.0.0.1.example.com", "accounts.example.com", "ftp://accounts.example.com", "https://"} {
		e := validEnv()
		e["BROKER_SIGNIN_ISSUER"] = bad
		_, err := Load(env(e))
		if want := "BROKER_SIGNIN_ISSUER must be an absolute https URL, or http to a loopback host"; err == nil || err.Error() != want {
			t.Errorf("BROKER_SIGNIN_ISSUER = %q: err = %v, want %q", bad, err, want)
		}
	}
}

func TestLoadRefusesAnIssuerHoldingACredential(t *testing.T) {
	const user, secret = "madeUpIssuerUser0123", "madeUpIssuerSecret0123"
	userinfo := user + ":" + secret + "@"
	pairs := map[string]string{
		"BROKER_K8S_OIDC_ISSUER":        "BROKER_K8S_OIDC_AUDIENCE",
		"BROKER_EXCHANGE_GITHUB_ISSUER": "BROKER_EXCHANGE_GITHUB_AUDIENCE",
	}
	for _, setting := range []string{"BROKER_SIGNIN_ISSUER", "BROKER_GOOGLE_OIDC_ISSUER", "BROKER_K8S_OIDC_ISSUER", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_AZURE_ISSUER"} {
		for shape, value := range map[string]string{
			"userinfo":                "https://" + userinfo + "issuer.example",
			"an @ past the host":      "https://" + user + "/" + secret + "@issuer.example",
			"a token in the query":    "https://issuer.example/?token=" + secret,
			"a token in the fragment": "https://issuer.example/#" + secret,
		} {
			t.Run(setting+"/"+shape, func(t *testing.T) {
				e := validEnv()
				e[setting] = value
				if audience, paired := pairs[setting]; paired {
					e[audience] = "agent-secrets"
				}
				_, err := Load(env(e))
				if err == nil || !strings.HasPrefix(err.Error(), setting+" cannot be read: ") || strings.Contains(err.Error(), user[:10]) || strings.Contains(err.Error(), secret[:10]) {
					t.Fatalf("Load = %v, want a refusal naming %s and no part of the credential", err, setting)
				}
			})
		}
	}
}

func signInOffEnv() map[string]string {
	e := validEnv()
	for _, name := range signInSettings {
		delete(e, name)
	}
	e["BROKER_SIGNIN"] = "off"
	return e
}

func TestLoadStartsABrokerWithSignInOff(t *testing.T) {
	cfg, err := Load(env(signInOffEnv()))
	if err != nil {
		t.Fatalf("Load(BROKER_SIGNIN=off, no sign-in setting) = %v, want a broker that starts", err)
	}
	if !cfg.PolicyConfiguration.SignInOff || cfg.SignIn != (approval.SignIn{}) {
		t.Fatalf("SignInOff = %v, SignIn = %+v; want sign-in off and no sign-in client", cfg.PolicyConfiguration.SignInOff, cfg.SignIn)
	}
}

func TestLoadValidatesPublicURL(t *testing.T) {
	for name, base := range map[string]func() map[string]string{"sign-in on": validEnv, "sign-in off": signInOffEnv} {
		for _, bad := range []string{"ftp://secrets.internal.example", "ws://secrets.internal.example", "unix://secrets.internal.example", "https://secrets.internal.example/broker", "secrets.internal.example"} {
			e := base()
			e["BROKER_PUBLIC_URL"] = bad
			if _, err := Load(env(e)); err == nil {
				t.Errorf("%s: Load accepted invalid BROKER_PUBLIC_URL=%q", name, bad)
			}
		}
		for _, good := range []string{"https://secrets.internal.example", "http://127.0.0.1:13380"} {
			e := base()
			e["BROKER_PUBLIC_URL"] = good
			if _, err := Load(env(e)); err != nil {
				t.Errorf("%s: Load(BROKER_PUBLIC_URL=%q) = %v, want it read", name, good, err)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadWithTheSwitchUnsetRefusesAnEmptySignIn(t *testing.T) {
	const want = "the broker's approval page needs BROKER_SIGNIN_ISSUER, BROKER_SIGNIN_CLIENT_ID, BROKER_SIGNIN_CLIENT_SECRET_FILE, BROKER_SIGNIN_DOMAIN; missing BROKER_SIGNIN_ISSUER, BROKER_SIGNIN_CLIENT_ID, BROKER_SIGNIN_CLIENT_SECRET_FILE, BROKER_SIGNIN_DOMAIN"
	for name, value := range map[string]*string{"unset": nil, "empty": new("")} {
		e := signInOffEnv()
		delete(e, "BROKER_SIGNIN")
		if value != nil {
			e["BROKER_SIGNIN"] = *value
		}
		if _, err := Load(env(e)); err == nil || err.Error() != want {
			t.Errorf("Load(BROKER_SIGNIN %s, no sign-in setting) = %v, want %q", name, err, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesSignInOffBesideASignInSetting(t *testing.T) {
	values := map[string]string{
		"BROKER_SIGNIN_ISSUER":             "https://accounts.example.com",
		"BROKER_SIGNIN_CLIENT_ID":          "broker-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": signInSecretFile,
		"BROKER_SIGNIN_DOMAIN":             "example.com",
		"BROKER_SIGNIN_SESSION_SECONDS":    "600",
		"BROKER_SIGNIN_DEVICE_AUDIENCE":    "example-device-client",
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		e := signInOffEnv()
		e[name] = values[name]
		want := "BROKER_SIGNIN=off turns the broker's person sign-in off, and " + name + " is set: set BROKER_SIGNIN=off or the sign-in settings, not both"
		if _, err := Load(env(e)); err == nil || err.Error() != want {
			t.Errorf("Load(BROKER_SIGNIN=off, %s) = %v, want %q", name, err, want)
		}
	}
	e := validEnv()
	e["BROKER_SIGNIN"] = "off"
	want := "BROKER_SIGNIN=off turns the broker's person sign-in off, and BROKER_SIGNIN_ISSUER, BROKER_SIGNIN_CLIENT_ID, BROKER_SIGNIN_CLIENT_SECRET_FILE, BROKER_SIGNIN_DOMAIN are set: set BROKER_SIGNIN=off or the sign-in settings, not both"
	if _, err := Load(env(e)); err == nil || err.Error() != want {
		t.Errorf("Load(BROKER_SIGNIN=off beside the four) = %v, want %q", err, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesSignInOffBesideTheJudge(t *testing.T) {
	e := judgeEnv()
	for _, name := range signInSettings {
		delete(e, name)
	}
	e["BROKER_SIGNIN"] = "off"
	const want = "BROKER_SIGNIN=off refuses at once every request that would wait for a person, so the broker's model judge, which decides such a request, would never run: unset the judge's settings (BROKER_JUDGE_MODEL_URL, BROKER_JUDGE_MODEL, BROKER_JUDGE_MODEL_AUDIENCE) or BROKER_SIGNIN"
	if _, err := Load(env(e)); err == nil || err.Error() != want {
		t.Fatalf("Load(BROKER_SIGNIN=off beside the judge) = %v, want %q", err, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAnySignInSwitchButOff(t *testing.T) {
	for _, bad := range []string{"OFF", "Off", " off", "off ", "disabled", "false", "0", "no", "none", "on", "true"} {
		for name, e := range map[string]map[string]string{"beside the sign-in settings": validEnv(), "with none": signInOffEnv()} {
			e["BROKER_SIGNIN"] = bad
			want := "BROKER_SIGNIN must be off or unset, got " + strconv.Quote(bad)
			if _, err := Load(env(e)); err == nil || err.Error() != want {
				t.Errorf("Load(BROKER_SIGNIN=%q %s) = %v, want %q", bad, name, err, want)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAnAirlockTestSettingItCannotActOn(t *testing.T) {
	for _, c := range []struct{ setting, value, want string }{
		{"BROKER_AIRLOCK_TEST_DIAL_ALLOW", "s.airlock.test", "must be <host>:<port>"},
		{"BROKER_AIRLOCK_TEST_DIAL_ALLOW", "s.airlock.test:https", "names no port number"},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS", "cluster.stack.test", "must be <host>:<port>, with neither empty"},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS", ":18085", "must be <host>:<port>, with neither empty"},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS", "127.0.0.1:", "must be <host>:<port>, with neither empty"},
		{"BROKER_AIRLOCK_TEST_RESOLVE", "s.airlock.test", "must be <host>=<address>"},
		{"BROKER_AIRLOCK_TEST_RESOLVE", "s.airlock.test=localhost", "names no IP address"},
		{"BROKER_AIRLOCK_TEST_RESOLVE", "s.airlock.test=127.0.0.1 s.airlock.test=127.0.0.2", "twice"},
		{"BROKER_AIRLOCK_TEST_KEEP_VALUES", "yes please", "must be true or false"},
		{"BROKER_AIRLOCK_TEST_NO_KIND", "off-ish", "must be true or false"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "https://microsoft.airlock.test", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "microsoft.airlock.test:443", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "Microsoft.Airlock.Test", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "microsoft.airlock.test.", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "127.0.0.4", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "-microsoft.airlock.test", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "microsoft-.airlock.test", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "*.airlock.test", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "microsoft.airlock.0x1f", "ends in a number"},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "ab--cd.airlock.test", "third and fourth characters"},
		{"BROKER_AIRLOCK_TEST_GITHUB_API_HOST", "Api.GitHub.Test", "must be a host name"},
		{"BROKER_AIRLOCK_TEST_GITHUB_API_HOST", "api.github.test:443", "must be a host name"},
		{"BROKER_JUDGE_TEST_SKIP_CHECKS", "skip", "must be true or false"},
	} {
		e := validEnv()
		e[c.setting] = c.value
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), c.setting) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s = %q: err = %v; want a refusal naming it and %q", c.setting, c.value, err, c.want)
		}
	}
	e := validEnv()
	e["BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS"] = userinfoURL("https", "stack", "do-not-print-this-password", "127.0.0.1:18085")
	if _, err := Load(env(e)); err == nil || strings.Contains(err.Error(), "do-not-print-this-password") {
		t.Errorf("BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS holding a URL with a password: err = %v; want a refusal that quotes no value", err)
	}
}

func TestLoadReadsDispatchForAssigneesWithoutAModelJudge(t *testing.T) {
	t.Parallel()
	e := signInOffEnv()
	e["BROKER_JUDGE_DISPATCH_URL"] = "https://dispatch.example"
	e["BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE"] = "/var/run/broker-exchange/token"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JudgeModelURL != "" || cfg.JudgeDispatchURL != "https://dispatch.example" {
		t.Fatalf("got judge model URL %q and Dispatch URL %q; want Dispatch without a model", cfg.JudgeModelURL, cfg.JudgeDispatchURL)
	}
}

func TestJudgeStartupCheckRequiresOneDispatchURL(t *testing.T) {
	t.Parallel()
	const check = "EX-42,0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"
	for _, tc := range []struct {
		name, access, check string
		wantError           bool
	}{
		{"different URL while enabled", "https://access.example", check, true},
		{"same URL while enabled", "https://judge.example/", check, false},
		{"different URL while disabled", "https://access.example", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_JUDGE_DISPATCH_URL"] = "https://judge.example"
			e["BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE"] = "/var/run/broker-exchange/token"
			e["BROKER_PROJECT_ACCESS_URL"] = tc.access
			e["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/var/run/project-access/token"
			e["BROKER_JUDGE_DISPATCH_CHECK"] = tc.check
			_, err := Load(env(e))
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "BROKER_JUDGE_DISPATCH_CHECK requires BROKER_PROJECT_ACCESS_URL and BROKER_JUDGE_DISPATCH_URL to name the same Dispatch URL") {
					t.Fatalf("Load returned %v; want the diagnostic to refuse differing URLs before startup", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoadRefusesMalformedJudgeDispatchCheck(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"EX-42", "EX-42,fixture", "EX-42,00000000-0000-0000-0000-000000000000",
		"ex-42,0ca0c519-0940-43a0-8d2d-ea8e99a2a34a", "EX-42,0CA0C519-0940-43A0-8D2D-EA8E99A2A34A",
		"EX-42,0ca0c519-0940-43a0-8d2d-ea8e99a2a34a,extra",
	} {
		e := judgeEnv()
		e["BROKER_PROJECT_ACCESS_URL"] = e["BROKER_JUDGE_DISPATCH_URL"]
		e["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/var/run/project-access/token"
		e["BROKER_JUDGE_DISPATCH_CHECK"] = input
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_JUDGE_DISPATCH_CHECK must be KEY,UUID") {
			t.Errorf("Load with startup check %q returned %v; want a format refusal", input, err)
		}
	}
}

var judgeSettings = []string{
	"BROKER_JUDGE_MODEL_URL", "BROKER_JUDGE_MODEL", "BROKER_JUDGE_MODEL_AUDIENCE",
}

func judgeEnv() map[string]string {
	e := validEnv()
	e["BROKER_JUDGE_MODEL_URL"] = "https://model.internal.example/v1"
	e["BROKER_JUDGE_MODEL"] = "claude-opus-4-5"
	e["BROKER_JUDGE_MODEL_AUDIENCE"] = "https://model.internal.example"
	e["BROKER_JUDGE_DISPATCH_URL"] = "https://dispatch.internal.example"
	e["BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE"] = "/var/run/secrets/exchange/token"
	return e
}

func TestLoadReadsTheJudgeSettings(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JudgeModelURL != "" || cfg.JudgeModel != "" || cfg.JudgeModelAudience != "" ||
		cfg.JudgeDispatchURL != "" || cfg.JudgeDispatchExchangeTokenFile != "" || cfg.JudgeModelAccount != "" {
		t.Fatalf("with none of them set the judge reads %+v; want every field empty", cfg)
	}

	e := judgeEnv()
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ setting, got string }{
		{"BROKER_JUDGE_MODEL_URL", cfg.JudgeModelURL},
		{"BROKER_JUDGE_MODEL", cfg.JudgeModel},
		{"BROKER_JUDGE_MODEL_AUDIENCE", cfg.JudgeModelAudience},
		{"BROKER_JUDGE_DISPATCH_URL", cfg.JudgeDispatchURL},
		{"BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE", cfg.JudgeDispatchExchangeTokenFile},
	} {
		if row.got != e[row.setting] {
			t.Errorf("%s reads %q; want %q", row.setting, row.got, e[row.setting])
		}
	}
	if cfg.JudgeModelProtocol != "anthropic-messages" {
		t.Errorf("the protocol with none named reads %q; want anthropic-messages", cfg.JudgeModelProtocol)
	}
	if cfg.JudgeModelAccount != "" {
		t.Errorf("BROKER_JUDGE_MODEL_ACCOUNT unset reads %q; want empty, the metadata server's identity token", cfg.JudgeModelAccount)
	}
	for _, protocol := range []string{"anthropic-messages", "openai-responses", "openai-chat", "azure-anthropic"} {
		e := judgeEnv()
		e["BROKER_JUDGE_MODEL_PROTOCOL"] = protocol
		cfg, err := Load(env(e))
		if err != nil || cfg.JudgeModelProtocol != protocol {
			t.Errorf("Load(BROKER_JUDGE_MODEL_PROTOCOL=%q) = (%q, %v); want it taken as it is", protocol, cfg.JudgeModelProtocol, err)
		}
	}
	e = judgeEnv()
	e["BROKER_JUDGE_MODEL_ACCOUNT"] = judgeAccount + " "
	if cfg, err = Load(env(e)); err != nil || cfg.JudgeModelAccount != judgeAccount {
		t.Errorf("Load(BROKER_JUDGE_MODEL_ACCOUNT=%q) = (%q, %v); want %q", e["BROKER_JUDGE_MODEL_ACCOUNT"], cfg.JudgeModelAccount, err, judgeAccount)
	}
}

const judgeAccount = "judge-model@example-project.iam.gserviceaccount.com"

// If this test fails because it is brittle, delete it.
func TestTheJudgeAccountAloneIsRefused(t *testing.T) {
	e := validEnv()
	e["BROKER_JUDGE_MODEL_ACCOUNT"] = judgeAccount
	_, err := Load(env(e))
	if err == nil || !strings.Contains(err.Error(), "BROKER_JUDGE_MODEL_ACCOUNT") || !strings.Contains(err.Error(), strconv.Quote(judgeAccount)) ||
		!strings.Contains(err.Error(), "needs "+strings.Join(judgeSettings, ", ")) {
		t.Fatalf("Load(BROKER_JUDGE_MODEL_ACCOUNT alone) = %v; want a refusal naming the setting, its value and the five a judge needs", err)
	}
	if _, named, _ := strings.Cut(err.Error(), "missing "); named != strings.Join(judgeSettings, ", ") {
		t.Errorf("Load(BROKER_JUDGE_MODEL_ACCOUNT alone) = %v; want all five named as missing", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheJudgeAccountIsHeldToOneServiceAccountEmail(t *testing.T) {
	for _, c := range []struct{ name, value, want string }{
		{"a person's address", "ada@example.com", "user-managed Google service account"},
		{"two accounts", judgeAccount + ", another-judge@example-project.iam.gserviceaccount.com", "user-managed Google service account"},
		{"an upper-case address", "Judge-Model@example-project.iam.gserviceaccount.com", "user-managed Google service account"},
		{"a service agent", "service-123456789012@gcp-sa-example.iam.gserviceaccount.com", "Google-managed service agent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := judgeEnv()
			e["BROKER_JUDGE_MODEL_ACCOUNT"] = c.value
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), "BROKER_JUDGE_MODEL_ACCOUNT") || !strings.Contains(err.Error(), strconv.Quote(c.value)) ||
				!strings.Contains(err.Error(), c.want) {
				t.Errorf("Load(BROKER_JUDGE_MODEL_ACCOUNT=%q) = %v; want a refusal naming the setting and the value, saying %q", c.value, err, c.want)
			}
		})
	}
	e := judgeEnv()
	e["BROKER_JUDGE_MODEL_ACCOUNT"] = judgeAccount
	if cfg, err := Load(env(e)); err != nil || cfg.JudgeModelAccount != judgeAccount {
		t.Errorf("Load(BROKER_JUDGE_MODEL_ACCOUNT=%q) = (%q, %v); want it taken as it is", judgeAccount, cfg.JudgeModelAccount, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadRefusesAHalfConfiguredJudge(t *testing.T) {
	for mask := 1; mask < 1<<len(judgeSettings)-1; mask++ {
		e := judgeEnv()
		var missing []string
		for i, name := range judgeSettings {
			if mask&(1<<i) == 0 {
				delete(e, name)
				missing = append(missing, name)
			}
		}
		_, err := Load(env(e))
		if err == nil {
			t.Errorf("Load without %v = nil error, want a refusal naming them", missing)
			continue
		}
		if !strings.Contains(err.Error(), strings.Join(judgeSettings, ", ")) {
			t.Errorf("Load without %v = %v, want a refusal naming all five in order", missing, err)
		}
		_, named, _ := strings.Cut(err.Error(), "missing ")
		if named != strings.Join(missing, ", ") {
			t.Errorf("Load without %v = %v, want a refusal naming exactly those as missing", missing, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheJudgeProtocolAloneIsRefused(t *testing.T) {
	for _, protocol := range []string{"anthropic-messages", "openai-chat"} {
		e := validEnv()
		e["BROKER_JUDGE_MODEL_PROTOCOL"] = protocol
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), strings.Join(judgeSettings, ", ")) {
			t.Errorf("Load(BROKER_JUDGE_MODEL_PROTOCOL=%q alone) = %v; want a refusal naming the five a judge needs", protocol, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheJudgeProtocolIsHeldToTheFour(t *testing.T) {
	for _, bad := range []string{"systemone", "Anthropic-Messages", "anthropic", " anthropic-messages", "openai"} {
		e := judgeEnv()
		e["BROKER_JUDGE_MODEL_PROTOCOL"] = bad
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "BROKER_JUDGE_MODEL_PROTOCOL") || !strings.Contains(err.Error(), strconv.Quote(bad)) ||
			!strings.Contains(err.Error(), "anthropic-messages, openai-responses, openai-chat, azure-anthropic") {
			t.Errorf("Load(BROKER_JUDGE_MODEL_PROTOCOL=%q) = %v; want a refusal naming the setting, the value and the four it takes", bad, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheJudgesURLsAreHeldToTheirForm(t *testing.T) {
	for _, setting := range []string{"BROKER_JUDGE_MODEL_URL", "BROKER_JUDGE_DISPATCH_URL"} {
		for _, bad := range []string{"model.internal.example", "//model.internal.example", "ftp://model.internal.example", "http://", "/v1/messages", "http://%zz"} {
			e := judgeEnv()
			e[setting] = bad
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "absolute http(s) URL") {
				t.Errorf("Load(%s=%q) = %v; want a refusal naming the variable", setting, bad, err)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectAccessSettingsComeTogether(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProjectAccessURL != "" || cfg.ProjectAccessTokenFile != "" {
		t.Fatalf("with neither set the broker reads URL %q and token file %q; want both empty", cfg.ProjectAccessURL, cfg.ProjectAccessTokenFile)
	}

	e := validEnv()
	e["BROKER_PROJECT_ACCESS_URL"] = "http://dispatch.internal.example:8766//"
	e["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/var/run/secrets/dispatch-access/token"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	if cfg.ProjectAccessURL != "http://dispatch.internal.example:8766" || cfg.ProjectAccessTokenFile != "/var/run/secrets/dispatch-access/token" {
		t.Fatalf("with both set the broker reads URL %q and token file %q; want the URL without its trailing slashes and the file as given", cfg.ProjectAccessURL, cfg.ProjectAccessTokenFile)
	}

	for set, missing := range map[string]string{
		"BROKER_PROJECT_ACCESS_URL":        "BROKER_PROJECT_ACCESS_TOKEN_FILE",
		"BROKER_PROJECT_ACCESS_TOKEN_FILE": "BROKER_PROJECT_ACCESS_URL",
	} {
		alone := validEnv()
		alone[set] = e[set]
		_, err := Load(env(alone))
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("Load(%s alone) = %v; want a refusal naming %s", set, err, missing)
		}
	}

	for _, bad := range []string{"dispatch.internal.example", "//dispatch.internal.example", "ftp://dispatch.internal.example", "http://", "http://%zz"} {
		e := validEnv()
		e["BROKER_PROJECT_ACCESS_URL"] = bad
		e["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/var/run/secrets/dispatch-access/token"
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_URL") || !strings.Contains(err.Error(), "absolute http(s) URL") {
			t.Errorf("Load(BROKER_PROJECT_ACCESS_URL=%q) = %v; want a refusal naming the variable", bad, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestHoldRequiresDeadlineIsAnOnOffSetting(t *testing.T) {
	withHold := func() map[string]string {
		e := validEnv()
		e["BROKER_PROJECT_ACCESS_URL"] = "http://dispatch.internal.example:8766"
		e["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/var/run/secrets/dispatch-access/token"
		return e
	}
	for _, c := range []struct {
		value string
		want  bool
	}{{"", false}, {"  ", false}, {"false", false}, {"0", false}, {"true", true}, {" TRUE ", true}, {"1", true}} {
		e := withHold()
		if c.value != "" {
			e["BROKER_HOLD_REQUIRES_DEADLINE"] = c.value
		}
		cfg, err := Load(env(e))
		if err != nil || cfg.HoldRequiresDeadline != c.want {
			t.Errorf("Load(BROKER_HOLD_REQUIRES_DEADLINE=%q) = (%t, %v); want %t", c.value, cfg.HoldRequiresDeadline, err, c.want)
		}
	}
	e := withHold()
	e["BROKER_HOLD_REQUIRES_DEADLINE"] = "required"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_HOLD_REQUIRES_DEADLINE") || !strings.Contains(err.Error(), "must be true or false") {
		t.Errorf("Load(BROKER_HOLD_REQUIRES_DEADLINE=%q) = %v; want a refusal naming the setting", "required", err)
	}

	e = validEnv()
	e["BROKER_HOLD_REQUIRES_DEADLINE"] = "true"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_HOLD_REQUIRES_DEADLINE") || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_URL") {
		t.Errorf("Load(BROKER_HOLD_REQUIRES_DEADLINE=true with no BROKER_PROJECT_ACCESS_URL) = %v; want a refusal naming both settings: that broker holds nobody", err)
	}
	e["BROKER_HOLD_REQUIRES_DEADLINE"] = "false"
	if cfg, err := Load(env(e)); err != nil || cfg.HoldRequiresDeadline {
		t.Errorf("Load(BROKER_HOLD_REQUIRES_DEADLINE=false with no BROKER_PROJECT_ACCESS_URL) = (%t, %v); want the start to go on with it off", cfg.HoldRequiresDeadline, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDirectoryURLIsGooglesUnlessSet(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DirectoryURL != "" {
		t.Fatalf("with BROKER_DIRECTORY_URL unset the broker reads %q; want nothing, so the reader calls Google's own address", cfg.DirectoryURL)
	}

	for value, want := range map[string]string{
		" https://directory.internal.example:8443// ": "https://directory.internal.example:8443",
		"http://127.0.0.1:8080/":                      "http://127.0.0.1:8080",
		"http://localhost:8080":                       "http://localhost:8080",
	} {
		e := validEnv()
		e["BROKER_DIRECTORY_URL"] = value
		if cfg, err = Load(env(e)); err != nil {
			t.Fatalf("Load(BROKER_DIRECTORY_URL=%q) = %v; want it taken", value, err)
		}
		if cfg.DirectoryURL != want {
			t.Fatalf("BROKER_DIRECTORY_URL %q is read as %q; want %q, without its spaces and trailing slashes", value, cfg.DirectoryURL, want)
		}
	}

	for _, bad := range []string{"directory.internal.example", "//directory.internal.example", "ftp://directory.internal.example", "http://", "http://%zz", "http://directory.internal.example:8080", "https://"} {
		e := validEnv()
		e["BROKER_DIRECTORY_URL"] = bad
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "BROKER_DIRECTORY_URL") || !strings.Contains(err.Error(), "absolute https URL, or http to a loopback host") {
			t.Errorf("Load(BROKER_DIRECTORY_URL=%q) = %v; want a refusal naming the variable and the rule", bad, err)
		}
	}
}

const groupReaderAccount = "group-reader@example-project.iam.gserviceaccount.com"

// If this test fails because it is brittle, delete it.
func TestTheDirectoryAccountIsAServiceAccount(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DirectoryAccount != "" {
		t.Fatalf("with BROKER_DIRECTORY_ACCOUNT unset the broker reads %q; want no reader account", cfg.DirectoryAccount)
	}

	e := validEnv()
	e["BROKER_DIRECTORY_ACCOUNT"] = " " + groupReaderAccount + "\n"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	if cfg.DirectoryAccount != groupReaderAccount {
		t.Fatalf("BROKER_DIRECTORY_ACCOUNT is read as %q; want %q", cfg.DirectoryAccount, groupReaderAccount)
	}

	for _, c := range []struct{ name, account, want string }{
		{"a person", "reader@example.com", "user-managed Google service account"},
		{"an upper-case address", "Group-Reader@example-project.iam.gserviceaccount.com", "user-managed Google service account"},
		{"a list", groupReaderAccount + " other-reader@example-project.iam.gserviceaccount.com", "user-managed Google service account"},
		{"a service agent", "service-123456789012@gcp-sa-example.iam.gserviceaccount.com", "Google-managed service agent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_DIRECTORY_ACCOUNT"] = c.account
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), "BROKER_DIRECTORY_ACCOUNT") || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Load(BROKER_DIRECTORY_ACCOUNT=%q) = %v; want a refusal naming the setting and %q", c.account, err, c.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestADirectoryAccountThatASecretBindsIsRefused(t *testing.T) {
	e := validEnv()
	e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com GROUP_READER=" + groupReaderAccount
	e["BROKER_DIRECTORY_ACCOUNT"] = groupReaderAccount
	_, err := Load(env(e))
	if err == nil || !strings.Contains(err.Error(), "the directory account is bound to a secret") || !strings.Contains(err.Error(), "GROUP_READER") || !strings.Contains(err.Error(), "BROKER_DIRECTORY_ACCOUNT") {
		t.Fatalf("Load with BROKER_DIRECTORY_ACCOUNT bound to GROUP_READER = %v; want a refusal saying the directory account is bound to a secret, naming it", err)
	}

	e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load with a reader account no secret binds = %v; want it loaded", err)
	}
	if cfg.DirectoryAccount != groupReaderAccount {
		t.Fatalf("BROKER_DIRECTORY_ACCOUNT is read as %q; want %q", cfg.DirectoryAccount, groupReaderAccount)
	}
}

func userinfoURL(scheme, user, password, rest string) string {
	return scheme + "://" + user + ":" + password + "@" + rest
}

func TestLoadRequesterPlacements(t *testing.T) {
	const setting = "BROKER_REQUESTER_PLACEMENTS"
	const box = "team-box@sample-project.iam.gserviceaccount.com"
	const subject = "system:serviceaccount:role-space:agent-session"
	const issuer = "https://cluster.example.com/oidc"
	for _, value := range []string{
		"Engineering=box=" + box,
		"engineering=box=" + subject,
		"engineering=pod=cluster.example.com=" + subject,
		"engineering=pod=" + issuer + "=" + box,
		"engineering=box=" + box + " research=box=" + box,
		"engineering=pod=" + issuer + "=" + subject + " research=pod=" + issuer + "=" + subject,
	} {
		e := validEnv()
		e[setting] = value
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("Load(%q) = %v; want a refusal naming %s", value, err, setting)
		}
	}
	e := validEnv()
	e[setting] = "engineering=box=" + box + " research=pod=" + issuer + "=" + subject
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if role := cfg.BoxRequesterRoles[identity.Account{Kind: google.Kind, Address: box}]; role != "engineering" {
		t.Errorf("box placement = %q; want engineering", role)
	}
	if role := cfg.PodRequesterRoles[[2]string{issuer, subject}]; role != "research" {
		t.Errorf("Pod placement = %q; want research", role)
	}
}
