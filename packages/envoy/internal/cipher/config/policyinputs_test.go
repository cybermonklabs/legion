package config

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
)

// outsideTheDigests is each setting that can change with no digest saying so, by why it gives a caller
// nothing. The settings Load refuses (removedVars) or ignores (ignoredVars) and what a secret store is
// opened with are not listed.
var outsideTheDigests = map[string][]string{
	"a mount of the rollout itself: a digest covers what its files hold": {
		"BROKER_PROFILES_FILE", "BROKER_CANDIDATE_PROFILES_FILE", "BROKER_CANDIDATE_POLICY_SETTINGS_FILE",
		"BROKER_POLICY_ACTIVATION_FILE", "BROKER_PROCESS_LOCK_DIR",
	},
	"a key, a certificate or a credential of the broker's own": {
		"BROKER_AIRLOCK_CA_CERT_FILE", "BROKER_AIRLOCK_CA_KEY_FILE", "BROKER_AIRLOCK_TLS_CERT_FILE", "BROKER_AIRLOCK_TLS_KEY_FILE",
		"BROKER_AZURE_TOKEN_FILE", "BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE", "BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE",
		"BROKER_CANDIDATE_PROXY_CA_POOL", "BROKER_ENVOY_ACCOUNT_TOKEN_FILE", "BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE",
		"BROKER_JUDGE_MODEL_ACCOUNT", "BROKER_JUDGE_MODEL_AUDIENCE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_SEED_FILE",
		"BROKER_NATS_XKEY_SEED_FILE", "BROKER_PROJECT_ACCESS_TOKEN_FILE", "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE",
		"BROKER_PROXY_CA_POOL", "BROKER_PROXY_RELEASE_ROOTS_FILE", "BROKER_SIGNIN_CLIENT_SECRET_FILE",
	},
	"where the broker is reached, or what it reaches that decides nothing": {
		"BROKER_AIRLOCK_LISTEN_ADDR", "BROKER_AIRLOCK_PROXY_URL", "BROKER_AIRLOCK_TLS_LISTEN_ADDR", "BROKER_DATABASE_URL",
		"BROKER_EDGE_LISTEN_ADDR", "BROKER_EDGE_MACHINE_LOGIN_URL", "BROKER_EDGE_URL", "BROKER_ENVOY_URL", "BROKER_LISTEN_ADDR",
		"BROKER_MACHINE_LOGIN_URL", "BROKER_METRICS_LISTEN_ADDR", "BROKER_NATS_URLS", "BROKER_PUBLIC_URL",
	},
	"how long, how often or how many, of what a caller was let in for": {
		"BROKER_ACCESS_TOKEN_SECONDS", "BROKER_AIRLOCK_IDLE_SECONDS", "BROKER_DRAIN_SECONDS", "BROKER_LAUNCHER_CREDENTIAL_SECONDS",
		"BROKER_LEASE_SECONDS", "BROKER_NATS_HOLD_POOL_SIZE", "BROKER_PROOF_SKEW_SECONDS", "BROKER_SESSION_CARRY_SECONDS",
		"BROKER_SIGNIN_SESSION_SECONDS", "BROKER_SWEEP_SECONDS",
	},
	"a check at the start, the form of a call, or the key of a rate limit": {
		"BROKER_JUDGE_DISPATCH_CHECK", "BROKER_JUDGE_MODEL_PROTOCOL", "BROKER_TRUSTED_PROXY_HEADER",
	},
	"read and checked, and nothing acts on it":   {"BROKER_PRIVATE_PROJECTS"},
	"where a development store keeps its values": {"BROKER_MEMORY_SECRETS_FILE"},
	"for a test or a local stack alone: cmd/cipherd refuses it on a production start": {
		"BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL", "BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", "BROKER_AIRLOCK_TEST_DIAL_ALLOW",
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE", "BROKER_AIRLOCK_TEST_GITHUB_API_HOST", "BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL",
		"BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL", "BROKER_AIRLOCK_TEST_KEEP_VALUES", "BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS",
		"BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE", "BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE", "BROKER_AIRLOCK_TEST_NO_KIND",
		"BROKER_AIRLOCK_TEST_RESOLVE", "BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE", "BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE",
		"BROKER_JUDGE_TEST_SKIP_CHECKS", "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "BROKER_PROXY_TEST_CA_URL",
		"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE", "BROKER_PROXY_TEST_RENEWAL_MARGIN", "BROKER_RESULT_GRANT_TEST_SECONDS",
		"BROKER_TEST_GIVE_UP", "BROKER_TEST_SECOND",
	},
}

// settingSources are the packages that read the broker's settings: this one, those that Load hands its
// environment to, and the command.
var settingSources = []string{
	".", "../identity/boot", "../identity/github", "../identity/google", "../identity/kubernetes", "../podperson",
	"../secretstore", "../secretstore/aws", "../secretstore/gcp", "../secretstore/memory", "../secretstore/onepassword",
	"../../oidc", "../../../cmd/cipherd",
}

// An activation compares the digests alone, so a setting that lets a caller in and is in none of them
// can differ between two processes with nobody told. This reads the names out of the source, since Load
// asks for some settings only beside others, and adds what Load asks for by a constant of a package not
// among settingSources. The setting it plants must be the one it reports. A policy setting counts as in
// a digest only where another value of it moves one (policySettingChanges). Names without BROKER_ are not
// read here: the host's and the pod's names, and what a cloud's own library reads for the broker's
// credential.
func TestEverySettingIsInADigestOrSaysWhyNot(t *testing.T) {
	const planted = "BROKER_NAMED_BY_A_LATER_IMAGE"
	read := map[string]bool{planted: true}
	named := regexp.MustCompile(`"(BROKER_[A-Z0-9_]*[A-Z0-9])"`)
	for _, directory := range settingSources {
		sources, err := filepath.Glob(filepath.Join(directory, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		sources = slices.DeleteFunc(sources, func(source string) bool { return strings.HasSuffix(source, "_test.go") })
		if len(sources) == 0 {
			t.Fatalf("no source is in %s, so this would pass with a setting of that package in no digest", directory)
		}
		for _, source := range sources {
			text, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			for _, found := range named.FindAllStringSubmatch(string(text), -1) {
				read[found[1]] = true
			}
		}
	}
	values := env(validEnv())
	if _, err := Load(func(setting string) string {
		if strings.HasPrefix(setting, "BROKER_") {
			read[setting] = true
		}
		return values(setting)
	}); err != nil {
		t.Fatal(err)
	}

	explained := slices.Clone(accessSettings)
	for _, setting := range PolicySettings() {
		if change, given := policySettingChanges[setting]; given && !slices.Contains(accessSettings, setting) {
			before, after := validEnv(), validEnv()
			for name, value := range change.beside {
				before[name], after[name] = value, value
			}
			maps.Copy(after, change.with)
			after[setting] = change.to
			if configurationDigest(t, before) == configurationDigest(t, after) {
				t.Errorf("%s=%s leaves the digest of the policy's configuration as it was", setting, change.to)
			}
			explained = append(explained, setting)
		}
	}
	for _, removed := range removedVars {
		explained = append(explained, removed.name)
	}
	for _, ignored := range ignoredVars {
		explained = append(explained, ignored.name)
	}
	for _, backend := range backends.All() {
		explained = append(explained, backend.OpenVariables()...)
	}
	for why, settings := range outsideTheDigests {
		for _, setting := range settings {
			if !read[setting] {
				t.Errorf("%s is listed as %q, and nothing here reads it", setting, why)
			}
			if slices.Contains(explained, setting) {
				t.Errorf("%s is listed as %q, and it is in a digest, removed, a secret store's, or listed twice", setting, why)
			}
		}
		explained = append(explained, settings...)
	}
	var unexplained []string
	for _, setting := range slices.Sorted(maps.Keys(read)) {
		if !slices.Contains(explained, setting) {
			unexplained = append(unexplained, setting)
		}
	}
	for _, setting := range givesAccess {
		both, one := env(map[string]string{setting: "kept dropped"}), env(map[string]string{setting: "kept"})
		if read[setting] && accessDigest(both) == accessDigest(one) {
			t.Errorf("%s gives a caller something, and the access digest is the same with an entry of it dropped: put it in accessSettings", setting)
		}
	}
	if !slices.Equal(unexplained, []string{planted}) {
		t.Errorf("in no digest and with no reason: %v; want the planted %s alone. Put a setting that lets a caller in or gives it something in accessSettings, and any other in outsideTheDigests", unexplained, planted)
	}
}

// policySettingChanges is, for each policy setting that is no access setting, another value than validEnv
// has for it, the settings both values need beside it, and those the other one needs with it.
var policySettingChanges = map[string]struct {
	to           string
	beside, with map[string]string
}{
	"BROKER_SECRETS_STORE":               {to: "memory", with: map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": "", "BROKER_MEMORY_SECRETS_FILE": "/fixture/never-opened.json"}},
	"BROKER_SECRETS_PREFIX":              {to: "example/other/"},
	"BROKER_SECRETS_SECOND_PREFIX":       {to: "example/second/"},
	"BROKER_SECRETS_KMS_KEY_ARN":         {to: "arn:aws:kms:us-east-1:111122223333:key/0987dcba-12ab-34cd-56ef-1234567890ab"},
	"BROKER_SECRETS_KMS_KEY_NAME":        {to: "projects/fixture-project/locations/global/keyRings/fixture/cryptoKeys/other", beside: gcpStore},
	"BROKER_ONEPASSWORD_VAULT":           {to: "fixturevault00000000000001", beside: onePasswordStore},
	"BROKER_SERVICE_ENROLLERS":           {to: "launcher=worker", beside: enrolledServices},
	"BROKER_SERVICE_ACCOUNT_SECRETS":     {to: "KEY=fixture-reader@fixture-project.iam.gserviceaccount.com"},
	"BROKER_AZURE_LOGIN_SECRET":          {to: "AZURE_LOGIN"},
	"BROKER_SIGNIN":                      {to: "off"},
	"BROKER_UPPERCASE_NAMES":             {to: "off"},
	"BROKER_GITHUB_APP_FIELD":            {to: "off"},
	"BROKER_GITHUB_APP_FIELD_REQUESTERS": {to: "ada@example.com"},
	"BROKER_GITHUB_APP_FIELD_SECRETS":    {to: "KEY"},
}

var (
	gcpStore = map[string]string{
		"BROKER_SECRETS_STORE": "gcp-secret-manager", "BROKER_SECRETS_KMS_KEY_ARN": "", "BROKER_SECRETS_PREFIX": "projects/000000000000/secrets/fixture-",
		"BROKER_SECRETS_KMS_KEY_NAME": "projects/fixture-project/locations/global/keyRings/fixture/cryptoKeys/fixture",
	}
	onePasswordStore = map[string]string{
		"BROKER_SECRETS_STORE": "onepassword", "BROKER_SECRETS_KMS_KEY_ARN": "", "BROKER_SECRETS_PREFIX": "fixture-",
		"BROKER_ONEPASSWORD_VAULT": "fixturevault00000000000000",
	}
	enrolledServices = map[string]string{
		"BROKER_SERVICES":       "worker=system:serviceaccount:fixture:worker",
		"BROKER_SERVICE_LOGINS": "launcher=system:serviceaccount:fixture:launcher",
	}
)

func configurationDigest(t *testing.T, values map[string]string) string {
	t.Helper()
	inputs, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, digest, err := inputs.Configuration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// givesAccess are settings that let a caller in or give it something, so a reason in
// outsideTheDigests would be wrong of them. Some are read by changes that merge apart from
// accessSettings, with no conflict for git to show: each counts from the change that first reads it
// here.
var givesAccess = []string{
	"BROKER_PERSON_ROSTER_GROUPS",
	// Which repositories' events an edge listener relays for a project.
	"BROKER_PROJECT_REPOSITORIES_URL",
	// Which Google session secrets the broker signs for, and with which key (INFRA-4518, INFRA-10049).
	"BROKER_GOOGLE_SESSION_ISSUE", "BROKER_GOOGLE_SESSION_SECRETS",
	// Whose protected consumers the NATS auth service denies to a grant.
	"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS",
	// Which Google accounts may read a NATS hold.
	"BROKER_NATS_HOLD_READERS",
	// The name that a permit and a trust rule belong to.
	"BROKER_NAME",
}

// If this test fails because it is brittle, delete it.
func TestPolicyInputsAndLoadShareOneResolvedDescriptor(t *testing.T) {
	values := validEnv()
	values["BROKER_SERVICES"] = "worker=system:serviceaccount:fixture:worker"
	values["BROKER_SERVICE_LOGINS"] = "launcher=system:serviceaccount:fixture:launcher"
	values["BROKER_SERVICE_ENROLLERS"] = "launcher=worker"
	values["BROKER_VM_SERVICES"] = "vm-worker=fixture-reader@fixture-project.iam.gserviceaccount.com"
	values["BROKER_GOOGLE_OIDC_AUDIENCE"] = "fixture-audience"
	values["BROKER_K8S_OIDC_ISSUER"] = "https://cluster.example"
	values["BROKER_K8S_OIDC_AUDIENCE"] = "fixture-pod-audience"
	inputs, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	got, digest, err := cfg.PolicyConfiguration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	want, wantDigest, err := inputs.Configuration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) || digest != wantDigest {
		t.Fatalf("Load's descriptor and LoadPolicyInputs' differ:\n%s\n%s", got, want)
	}
	if services := inputs.Configuration.RegisteredServices; !slices.Equal(services, []string{"vm-worker", "worker"}) {
		t.Fatalf("registered services = %v, want BROKER_SERVICES' and BROKER_VM_SERVICES' services", services)
	}
	if enrollers := inputs.Configuration.ServiceEnrollers; !maps.Equal(enrollers, map[string]string{"launcher": "worker"}) {
		t.Fatalf("service enrollers = %v, want the enroller service to its pod service's name", enrollers)
	}
	for _, name := range []string{"BROKER_SECRETS_STORE", "BROKER_UPPERCASE_NAMES", "BROKER_GITHUB_APP_FIELD"} {
		if !slices.Contains(inputs.Defaulted, name) {
			t.Errorf("defaulted lacks %s: %v", name, inputs.Defaulted)
		}
	}
	moved := maps.Clone(values)
	moved["BROKER_SERVICES"] = "worker=system:serviceaccount:another:worker"
	moved["BROKER_GOOGLE_OIDC_AUDIENCE"] = "another-audience"
	other, err := LoadPolicyInputs(env(moved))
	if err != nil {
		t.Fatal(err)
	}
	if _, otherDigest, err := other.Configuration.Descriptor(); err != nil || otherDigest != digest {
		t.Fatalf("an account moved to another namespace for the same service, and another audience, changed the descriptor: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it writes the package variable uppercaseNamesDefault.
func TestAnImageDefaultChangesTheSharedPolicyDescriptor(t *testing.T) {
	previous := uppercaseNamesDefault
	t.Cleanup(func() { uppercaseNamesDefault = previous })
	values := validEnv()
	uppercaseNamesDefault = uppercaseNamesOnValue
	first, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, before, _ := first.Configuration.Descriptor()
	uppercaseNamesDefault = uppercaseNamesOffValue
	second, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := second.Configuration.Descriptor()
	cfg, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, loaded, _ := cfg.PolicyConfiguration.Descriptor()
	if before == after || after != loaded || !cfg.PolicyConfiguration.UppercaseNamesOff {
		t.Fatalf("the image default was not one default of Load and the descriptor: before %s, after %s, Load's %s, UppercaseNamesOff %t", before, after, loaded, cfg.PolicyConfiguration.UppercaseNamesOff)
	}
}
