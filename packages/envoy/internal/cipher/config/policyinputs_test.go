package config

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		"BROKER_ENVOY_WAKE_TOKEN_FILE", "BROKER_TAILSCALE_TOKEN_FILE",
		"BROKER_JUDGE_MODEL_ACCOUNT", "BROKER_JUDGE_MODEL_AUDIENCE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_SEED_FILE",
		"BROKER_NATS_XKEY_SEED_FILE", "BROKER_PROJECT_ACCESS_TOKEN_FILE", "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE",
		"BROKER_PROXY_CA_POOL", "BROKER_PROXY_RELEASE_ROOTS_FILE", "BROKER_SIGNIN_CLIENT_SECRET_FILE",
	},
	"where the broker is reached, or what it reaches that decides nothing": {
		"BROKER_AIRLOCK_LISTEN_ADDR", "BROKER_AIRLOCK_PROXY_URL", "BROKER_AIRLOCK_TLS_LISTEN_ADDR",
		"BROKER_EDGE_LISTEN_ADDR", "BROKER_EDGE_MACHINE_LOGIN_URL", "BROKER_EDGE_URL", "BROKER_ENVOY_URL", "BROKER_LISTEN_ADDR",
		"BROKER_MACHINE_LOGIN_URL", "BROKER_METRICS_LISTEN_ADDR", "BROKER_NATS_URLS", "BROKER_PUBLIC_URL",
	},
	"database connection URLs can hold passwords, so the rollout receipt must be independent of them": {
		"BROKER_DATABASE_URL", NATSLoginDatabaseVariable,
	},
	"how the broker delivers a receipt after deciding a request": {
		"BROKER_ENVOY_WAKE_LANE", "BROKER_ENVOY_WAKE_NATS_URLS",
	},
	"version guidance for a client too old to use native session mail": {
		NATSNativeInstallVariable,
	},
	"how long, how often or how many, of what a caller was let in for": {
		"BROKER_ACCESS_TOKEN_SECONDS", "BROKER_AIRLOCK_IDLE_SECONDS", "BROKER_DRAIN_SECONDS", "BROKER_LAUNCHER_CREDENTIAL_SECONDS",
		"BROKER_LEASE_SECONDS", "BROKER_NATS_HOLD_POOL_SIZE", "BROKER_PROOF_SKEW_SECONDS", "BROKER_SESSION_CARRY_SECONDS",
		"BROKER_NATS_PATH_POOL_SIZE",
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
		"BROKER_AIRLOCK_TEST_TAILSCALE_TOKEN_URL",
		"BROKER_JUDGE_TEST_SKIP_CHECKS", "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "BROKER_PROXY_TEST_CA_URL",
		"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE", "BROKER_PROXY_TEST_RENEWAL_MARGIN", "BROKER_RESULT_GRANT_TEST_SECONDS",
		"BROKER_TEST_GIVE_UP", "BROKER_TEST_SECOND",
	},
}

// settingSources are the packages that read the broker's settings: this one, those that Load hands its
// environment to, and the command.
var settingSources = []string{
	".", "../identity/aws", "../identity/boot", "../identity/github", "../identity/google", "../identity/kubernetes", "../podperson",
	"../secretstore", "../secretstore/aws", "../secretstore/gcp", "../secretstore/memory", "../secretstore/onepassword",
	"../../oidc", "../../../cmd/cipherd",
}

// TestEverySettingIsInADigestOrSaysWhyNot checks the sources because Load reads some settings only
// when others are set. It also records the settings Load asks for using constants from other
// packages. The planted setting checks that the census reports a new name it cannot classify.
func TestEverySettingIsInADigestOrSaysWhyNot(t *testing.T) {
	const planted = "BROKER_NAMED_BY_A_LATER_IMAGE"
	read := map[string]bool{}
	named := regexp.MustCompile(`^BROKER_[A-Z0-9_]*[A-Z0-9]$`)
	readSettings := func(path string, source any) {
		t.Helper()
		file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.ValueSpec:
				if len(node.Names) == 1 && node.Names[0].Name == "accessSettings" {
					return false
				}
			case *ast.FuncDecl:
				if node.Name.Name == "accessDigest" {
					return false
				}
			case *ast.BasicLit:
				if node.Kind == token.STRING {
					if value, err := strconv.Unquote(node.Value); err == nil && named.MatchString(value) {
						read[value] = true
					}
				}
			}
			return true
		})
	}
	readSettings("planted.go", "package config\nconst introduced = "+strconv.Quote(planted))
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
			readSettings(source, nil)
		}
	}

	var explained []string
	for _, setting := range accessDigestInputs {
		if !read[setting] {
			t.Errorf("%s is expected to change access, but no configuration source names it outside the digest", setting)
			continue
		}
		both := env(map[string]string{setting: "kept dropped"})
		one := env(map[string]string{setting: "kept"})
		if accessDigest(both) == accessDigest(one) {
			t.Errorf("changing %s leaves the access digest unchanged", setting)
			continue
		}
		explained = append(explained, setting)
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

	for _, setting := range PolicySettings() {
		if change, given := policySettingChanges[setting]; given && !slices.Contains(accessDigestInputs, setting) {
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
	emptyAccessDigest := accessDigest(env(nil))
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
		if !slices.Contains(accessDigestInputs, setting) && accessDigest(env(map[string]string{setting: "kept"})) != emptyAccessDigest {
			t.Errorf("changing %s changes the access digest, but the setting does not give access", setting)
		}
		if !slices.Contains(explained, setting) {
			unexplained = append(unexplained, setting)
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
	"BROKER_SECRETS_SECOND_PREFIX":       {to: "projects/000000000000/secrets/other-", beside: gcpStore},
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

func loadAccessDigestConfig(t *testing.T, values map[string]string) Config {
	t.Helper()
	cfg, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func natsAccessDigestEnv(t *testing.T) map[string]string {
	t.Helper()
	values := validEnv()
	values["BROKER_NATS_SEED_FILE"], values["BROKER_NATS_ISSUER_SEED_FILE"], values["BROKER_NATS_XKEY_SEED_FILE"], _ = natsSeeds(t)
	values["BROKER_NATS_URLS"] = "nats://hub.example:4222"
	values["BROKER_NATS_LEGION_PROJECTS"] = "FIXTURE"
	values["BROKER_NATS_LISTENER_MACHINE_IDS"] = "dev-stack"
	return values
}

func TestAWSAccessDigestPreservesAudienceWhitespace(t *testing.T) {
	if !slices.Contains(PolicySettings(), "BROKER_AWS_MACHINE_ROLES") {
		t.Skip("the Amazon identity provider is disabled in this build")
	}
	values := natsAccessDigestEnv(t)
	values["BROKER_AWS_OIDC_ISSUER"] = "https://issuer.example"
	values["BROKER_AWS_OIDC_AUDIENCE"] = "broker"
	values["BROKER_NATS_AWS_AUDIENCE"] = "envoy-nats"
	values["BROKER_NATS_SERVICES"] = "dispatch/dev-stack/*=arn:aws:iam::111122223333:role/workloads/dispatch"
	for _, setting := range []string{"BROKER_AWS_OIDC_AUDIENCE", "BROKER_NATS_AWS_AUDIENCE"} {
		t.Run(setting, func(t *testing.T) {
			configured := maps.Clone(values)
			configured[setting] = "broker audience"
			first := loadAccessDigestConfig(t, configured).AccessDigest
			configured[setting] = "broker  audience"
			second := loadAccessDigestConfig(t, configured).AccessDigest
			if first == second {
				t.Error("changing the audience's interior whitespace left the access digest unchanged")
			}
			configured[setting] = " \tbroker  audience\n"
			if loadAccessDigestConfig(t, configured).AccessDigest != second {
				t.Error("adding whitespace around the audience changed the access digest")
			}
		})
	}
}

func TestAWSAccessDigestIgnoresRoleOrder(t *testing.T) {
	const (
		setting = "BROKER_AWS_MACHINE_ROLES"
		first   = "job=arn:aws:iam::111122223333:role/workloads/Job"
		second  = "worker=arn:aws:iam::111122223333:role/workloads/Worker"
	)
	if !slices.Contains(PolicySettings(), setting) {
		t.Skip("the Amazon identity provider is disabled in this build")
	}
	values := validEnv()
	values["BROKER_AWS_OIDC_ISSUER"], values["BROKER_AWS_OIDC_AUDIENCE"] = "https://issuer.example", "broker"
	values[setting] = first + " " + second
	ordered := loadAccessDigestConfig(t, values)
	values[setting] = "\t" + second + "\n" + first + " "
	reordered := loadAccessDigestConfig(t, values)
	if !maps.Equal(ordered.Identity.MachineServices(), reordered.Identity.MachineServices()) {
		t.Fatal("reordering changed the parsed role bindings")
	}
	if ordered.AccessDigest != reordered.AccessDigest {
		t.Error("reordering the same role bindings changed the access digest")
	}
	values[setting] = first + " " + first
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), setting) {
		t.Error("loading a duplicate role did not return a refusal naming the role setting")
	}
}

func TestAWSAccessDigestKeepsItsEncoding(t *testing.T) {
	for _, row := range []struct {
		audience, digest string
	}{
		{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"broker", "59d0c138994486bc5a1391db6a1a0fb9ae3269b2df4842390a5b45dc94f8baeb"},
	} {
		values := map[string]string{"BROKER_AWS_OIDC_AUDIENCE": row.audience}
		if got := accessDigest(env(values)); got != row.digest {
			t.Errorf("access digest for audience %q = %s, want %s", row.audience, got, row.digest)
		}
	}
}

func TestAccessDigestTracksGrantSettings(t *testing.T) {
	nats := natsAccessDigestEnv(t)
	native := map[string]string{NATSSessionProfilesVariable: "legacy,native", NATSNativeInstallVariable: "tool 1.2.3 or later"}
	for _, row := range []struct {
		setting, before, after string
		beside                 map[string]string
	}{
		{requesterPlacementsSetting, "engineering=box=team-box@sample-project.iam.gserviceaccount.com", "research=box=team-box@sample-project.iam.gserviceaccount.com", nil},
		{"BROKER_TAILSCALE_FEDERATION_SECRET", "FIRST_TAILNET=exampleCNTRL-exampleCNTRL", "SECOND_TAILNET=exampleCNTRL-exampleCNTRL", map[string]string{"BROKER_TAILSCALE_TOKEN_FILE": "/fixture/tailscale-token"}},
		{NATSSessionProfilesVariable, "legacy,native", "restore", native},
		{NATSNativeSessionsVariable, "ses_a ses_b", "ses_a", native},
		{NATSNewSessionPathVariable, "legacy", "native", native},
		{"BROKER_NATS_STREAMS_OPERATOR_MADE", "false", "true", nil},
		{NATSServerNamesVariable, "hub-a,hub-b", "hub-a", map[string]string{
			"BROKER_K8S_OIDC_ISSUER": "https://cluster.example", "BROKER_K8S_OIDC_AUDIENCE": "broker",
			"BROKER_NATS_K8S_AUDIENCE": "envoy-nats", "NATS_SERVICE_TOKEN_FILE": "/fixture/nats-token",
			"BROKER_NATS_SERVICES": "connection-cut/-/*=system:serviceaccount:example-ns:example-broker",
		}},
	} {
		t.Run(row.setting, func(t *testing.T) {
			values := maps.Clone(nats)
			maps.Copy(values, row.beside)
			values[row.setting] = row.before
			before := loadAccessDigestConfig(t, values).AccessDigest
			values[row.setting] = row.after
			if loadAccessDigestConfig(t, values).AccessDigest == before {
				t.Error("changing the setting left the access digest unchanged")
			}
		})
	}
}

func TestDatabaseCredentialsAreOutsideTheAccessDigest(t *testing.T) {
	values := validEnv()
	values["BROKER_DATABASE_URL"] = "postgres://broker@database.example/broker"
	values[NATSLoginDatabaseVariable] = "postgres://broker@login.example/broker"
	without := loadAccessDigestConfig(t, values).AccessDigest
	values["BROKER_DATABASE_URL"] = "postgres://broker:fixture-password@database.example/broker"
	values[NATSLoginDatabaseVariable] = "postgres://broker:fixture-password@login.example/broker"
	if loadAccessDigestConfig(t, values).AccessDigest != without {
		t.Error("adding database credentials changed the access digest")
	}
}

var accessDigestInputs = []string{
	"BROKER_ACTOR_PILOT", "BROKER_AIRLOCK_CLUSTER_RANGES", "BROKER_API_ACCOUNTS",
	"BROKER_AWS_MACHINE_ROLES", "BROKER_AWS_OIDC_AUDIENCE", "BROKER_AWS_OIDC_ISSUER", "BROKER_AZURE_ISSUER",
	"BROKER_DIRECTORY_ACCOUNT", "BROKER_DIRECTORY_URL", "BROKER_DISPATCH_SIGNIN",
	"BROKER_EXCHANGE_ACCOUNTS", "BROKER_EXCHANGE_DEPLOY_WORKFLOWS", "BROKER_EXCHANGE_GITHUB_AUDIENCE",
	"BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_INTROSPECTORS", "BROKER_EXCHANGE_ISSUE_CREATE_PODS",
	"BROKER_EXCHANGE_JOB_ACCOUNTS", "BROKER_EXCHANGE_JOB_WORKFLOWS", "BROKER_EXCHANGE_K8S_AUDIENCE",
	"BROKER_EXCHANGE_K8S_ISSUER", "BROKER_EXCHANGE_READ_ACCOUNTS", "BROKER_EXCHANGE_RESULT_WORKFLOWS",
	"BROKER_EXCHANGE_WORKFLOWS", "BROKER_GITHUB_APP_OPERATIONS", "BROKER_GITHUB_APP_REPOSITORIES",
	"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_GOOGLE_OIDC_ISSUER", "BROKER_HOLD_REQUIRES_DEADLINE",
	"BROKER_JUDGE_DISPATCH_URL", "BROKER_JUDGE_MODEL", "BROKER_JUDGE_MODEL_URL",
	"BROKER_K8S_OIDC_AUDIENCE", "BROKER_K8S_OIDC_ISSUER", "BROKER_KMS_APP_SECRETS",
	"BROKER_NATS_ACCOUNT", "BROKER_NATS_AWS_AUDIENCE", "BROKER_NATS_CLICKHOUSE_ISSUER",
	"BROKER_NATS_GOOGLE_AUDIENCE", "BROKER_NATS_HOLD_READ", "BROKER_NATS_HOLD_READERS",
	"BROKER_NATS_HOLD_SIGNING_KEYS", "BROKER_NATS_K8S_AUDIENCE", "BROKER_NATS_LEGION_PROJECTS",
	"BROKER_NATS_LISTENER_MACHINE_IDS", "BROKER_NATS_NATIVE_SESSIONS", "BROKER_NATS_NEW_SESSION_PATH",
	"BROKER_NATS_SERVER_NAMES", "BROKER_NATS_SERVICES", "BROKER_NATS_SESSION_PROFILES", "BROKER_NATS_STREAMS_OPERATOR_MADE",
	"BROKER_PANE_REGISTRARS", "BROKER_PERSON_CONTAINERS", "BROKER_PERSON_DOMAIN",
	"BROKER_PERSON_POD_ACCOUNT", "BROKER_PERSON_POD_API", "BROKER_PERSON_POD_ATTESTED_AFTER",
	"BROKER_PERSON_POD_ISSUER", "BROKER_PERSON_ROSTER_GROUPS", "BROKER_POD_OPERATORS",
	"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_POD_REGISTRARS",
	"BROKER_PROJECT_ACCESS_URL", "BROKER_PROJECT_REPOSITORIES_URL", "BROKER_PROXY_PRIVATE_UPSTREAM",
	"BROKER_REQUESTER_PLACEMENTS", "BROKER_RESTRICTED_POD_SERVICES", "BROKER_SERVICES",
	"BROKER_SERVICE_ACCOUNT_MINT_SOURCES", "BROKER_SERVICE_LOGINS", "BROKER_SESSION_ACCOUNT_PAIRS",
	"BROKER_SESSION_HANDOVERS", "BROKER_SIGNIN_CLIENT_ID", "BROKER_SIGNIN_DEVICE_AUDIENCE",
	"BROKER_SIGNIN_DOMAIN", "BROKER_SIGNIN_ISSUER", "BROKER_SIGNIN_WORKSPACE_DOMAINS",
	"BROKER_SLACK_CHAIN_KMS_KEY", "BROKER_TAILSCALE_FEDERATION_SECRET",
	"BROKER_VM_EXCHANGE_ACCOUNTS", "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", "BROKER_VM_INSTANCES", "BROKER_VM_PROJECTS",
	"BROKER_VM_SERVICES",
}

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
