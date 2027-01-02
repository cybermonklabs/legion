package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func configurationBrokerEnv(t *testing.T, database string, values map[string]string) []string {
	t.Helper()
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	env := []string{"BROKER_DATABASE_URL=" + database, "BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0"}
	for _, name := range names {
		env = append(env, name+"="+values[name])
	}
	return env
}

func adoptedIdentity(t *testing.T, broker *brokerProcess) policy.HeadIdentity {
	t.Helper()
	lines := recordsWith(broker.Boot, policy.PolicyRevisionMessage, nil)
	if len(lines) != 1 {
		t.Fatalf("adoption lines=%d, want one before listening; boot:\n%s", len(lines), broker.Boot)
	}
	text, ok := lines[0]["identity"].(string)
	if !ok {
		t.Fatalf("identity is not one canonical string: %+v", lines[0])
	}
	var identity policy.HeadIdentity
	if err := json.Unmarshal([]byte(text), &identity); err != nil {
		t.Fatal(err)
	}
	canonical, err := identity.Canonical()
	if err != nil || string(canonical) != text {
		t.Fatalf("adoption identity is not canonical: %q %v", text, err)
	}
	return identity
}

func TestAConfigurationConflictFailsStartup(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	database := storetest.URL(t)
	values := withSettings(map[string]string{"BROKER_MEMORY_SECRETS_FILE": emptyMemoryFile(t), "BROKER_UPPERCASE_NAMES": "on"})
	first := startBroker(t, brokerOptions{Binary: binary, Env: configurationBrokerEnv(t, database, values)})
	requireHealthy(t, first.Addr)
	values["BROKER_UPPERCASE_NAMES"] = "off"
	second := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: configurationBrokerEnv(t, database, values)})
	testwait.Until(t, "the conflicting binary to refuse startup or incorrectly begin serving", func() (string, bool) {
		select {
		case <-second.Exited:
			return second.Log(), true
		default:
		}
		return second.Log(), len(recordsWith(second.Log(), "broker listening", nil)) != 0
	})
	select {
	case <-second.Exited:
	default:
		t.Fatal("same-generation configuration conflict served requests")
	}
	if second.Cmd.ProcessState.Success() {
		t.Fatal("configuration conflict exited successfully")
	}
	for _, want := range []string{"candidate generation=0", "head revision=1", "configuration="} {
		if !strings.Contains(second.Log(), want) {
			t.Fatalf("startup conflict lacks %q:\n%s", want, second.Log())
		}
	}
	requireHealthy(t, first.Addr)
}

const (
	loaderOtherPrefix = "example/other-secrets/"
	loaderWorker      = "worker"
	loaderLauncher    = "launcher"
	loaderPerson      = "person@example.com"
	loaderDevAccount  = "dev-person@example-agent-identities.iam.gserviceaccount.com"
	otherPrefixSecret = "OTHER_KEY"
	launcherSecret    = "LAUNCHER_KEY"
	devBoundSecret    = "ACCOUNT_DEV_BOUND"
	projectSecret     = "PROJECT_KEY"
	uppercaseSecret   = "UPPER_KEY"
	appSecret         = "APP_KEY"
	azureSecret       = "azure.acme.login"
	loaderMintSource  = "minting-source@example-agent-identities.iam.gserviceaccount.com"
)

var otherPrefixID = loaderOtherPrefix + strings.TrimPrefix(policytest.ID(otherPrefixSecret), policytest.Prefix)

func loaderSecrets() *memory.Store {
	other := policytest.Secret(otherPrefixSecret, "shared", policy.TierAgent, "other")
	other.Name = otherPrefixID
	devBound := policytest.TypeSecret(devBoundSecret, loaderPerson, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	devBound.Tags[policy.TagRequesters] = loaderPerson + " " + loaderWorker
	project := policytest.Secret(projectSecret, "shared", policy.TierAgent, "project")
	project.Tags[policy.TagProject] = "PRIV"
	return memory.New(other, devBound, project,
		policytest.Secret(launcherSecret, loaderLauncher, policy.TierAgent, "launcher"),
		policytest.Secret(uppercaseSecret, "shared", policy.TierAgent, "uppercase"),
		policytest.TypeSecret(appSecret, "shared", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
}

type configurationBoot struct {
	cfg     config.Config
	st      *store.Store
	current *policy.Current
	machine *requests.Machine
}

func bootConfiguration(t *testing.T, cfg config.Config) (configurationBoot, string) {
	t.Helper()
	st, secretStore := storetest.Open(t), loaderSecrets()
	profiles := policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile(appSecret)))
	current, err := policy.NewCurrent(t.Context(), policyLoader(cfg, st, secretStore, profiles, metrics.New(), nil, secrets.GitHubApp{}), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, digest, err := cfg.PolicyConfiguration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if got := current.Get().Head.ConfigurationDigest; got != digest {
		t.Fatalf("the head's configuration digest is %s, want %s, the digest of the configuration the boot was built from", got, digest)
	}
	fresh := func(context.Context, string, time.Time) (bool, error) { return true, nil }
	return configurationBoot{cfg: cfg, st: st, current: current, machine: newRequestMachine(cfg, st, current, fresh, nil, nil, nil, nil, nil)}, digest
}

func servedOutcome(name, id string) func(*testing.T, configurationBoot) string {
	return func(_ *testing.T, b configurationBoot) string {
		set := b.current.Get()
		if _, served := set.Secrets[name]; served {
			return "served"
		}
		if refusal, refused := set.Refused[id]; refused {
			return refusal.Reason
		}
		return "absent"
	}
}

// mintOutcome gives each minter the binding a release would: the one the published policy's own
// configuration makes (requests.mintRequest).
func mintOutcome(t *testing.T, b configurationBoot) string {
	bound := b.current.Get().Configuration().ServiceAccounts[devBoundSecret]
	var answers []string
	for _, secretType := range []string{policy.TypeGoogleServiceAccount, policy.TypeAnthropicFederation} {
		_, err := b.machine.Minters[secretType].Mint(t.Context(), secrets.MintRequest{Name: devBoundSecret, Source: devBoundSecret, Type: secretType, HumanTier: true, Value: policytest.TypeValue(secretType), BoundAccount: bound, NameAccount: bound})
		switch {
		case errors.Is(err, secrets.ErrMintNotBound) && strings.Contains(err.Error(), "binds no Google service account"):
			answers = append(answers, secretType+" unbound")
		case errors.Is(err, secrets.ErrMintNotBound) && strings.Contains(err.Error(), "to "+loaderDevAccount+", which its stored value does not name"):
			answers = append(answers, secretType+" bound to "+loaderDevAccount)
		default:
			answers = append(answers, fmt.Sprintf("%s %v", secretType, err))
		}
	}
	return strings.Join(answers, ", ")
}

func azureLoginOutcome(t *testing.T, b configurationBoot) string {
	_, err := b.machine.Minters[policy.TypeAzureLogin].Mint(t.Context(), secrets.MintRequest{Name: azureSecret, Source: azureSecret, Type: policy.TypeAzureLogin, Value: policytest.TypeValue(policy.TypeAzureLogin),
		AzureLoginSecret: b.current.Get().Configuration().AzureLoginSecret})
	switch {
	case errors.Is(err, secrets.ErrMintRefused) && strings.Contains(err.Error(), "requires the configured human-tier secret"):
		return "the projected token's secret"
	case errors.Is(err, secrets.ErrMintRefused) && strings.Contains(err.Error(), "only while BROKER_AZURE_ISSUER names the cluster's issuer"):
		return "its own ServiceAccount"
	}
	return fmt.Sprint(err)
}

// mintSourceOutcome is the account the boot's request machine holds as devBoundSecret's minting
// source, the one a release of it reads the live token record of, or none.
func mintSourceOutcome(_ *testing.T, b configurationBoot) string {
	if source := b.machine.GoogleMintSources[devBoundSecret]; source != "" {
		return source
	}
	return "none"
}

func gitHubFieldOutcome(t *testing.T, b configurationBoot) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	credential, enrollment := uuid.NewString(), uuid.NewString()
	if _, err := b.st.Pool.Exec(t.Context(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'devbox-test',$3,'{}'::jsonb, now() + interval '30 days')`, credential, loaderPerson, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.st.Pool.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + interval '1 hour')`, enrollment, "box-"+enrollment, loaderPerson, thumbprint, credential); err != nil {
		t.Fatal(err)
	}
	compact, err := record.Sign(key, b.cfg.PublicURL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: appSecret, Actions: []string{"inject"}}},
		"release the App an earlier client names", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req, err := b.machine.CreateNarrowed(t.Context(), ciphertest.Principal(t, b.machine, enrollment), compact, "", requests.GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
	switch {
	case err == nil && req.State == "granted":
		return "granted"
	case errors.Is(err, requests.ErrGitHubAppFieldRefused) && strings.Contains(err.Error(), "BROKER_GITHUB_APP_FIELD_REQUESTERS does not name it"):
		return "refused by the requesters"
	case errors.Is(err, requests.ErrGitHubAppFieldRefused) && strings.Contains(err.Error(), "BROKER_GITHUB_APP_FIELD_SECRETS does not name"):
		return "refused by the secrets"
	}
	return fmt.Sprintf("%+v, %v", req, err)
}

func TestTheBootServesUnderItsConfigurationsDigest(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"BROKER_DATABASE_URL":             "postgres://unused",
		"BROKER_PUBLIC_URL":               "http://127.0.0.1:0",
		"BROKER_SECRETS_STORE":            memory.Name,
		"BROKER_SECRETS_PREFIX":           policytest.Prefix,
		"BROKER_MEMORY_SECRETS_FILE":      "/fixture/values-never-opened.json",
		"BROKER_SERVICES":                 loaderWorker + "=system:serviceaccount:fixture:worker",
		"BROKER_SIGNIN":                   "off",
		"BROKER_GITHUB_APP_FIELD_SECRETS": appSecret,
	}
	base, err := config.Load(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		input           string
		change          func(*policy.Configuration)
		subject         string
		outcome         func(*testing.T, configurationBoot) string
		before, changed string
	}{
		{"prefix", func(c *policy.Configuration) { c.Prefix = loaderOtherPrefix },
			otherPrefixSecret, servedOutcome(otherPrefixSecret, otherPrefixID), "absent", "served"},
		{"registered_services", func(c *policy.Configuration) {
			c.RegisteredServices = append(slices.Clone(c.RegisteredServices), loaderLauncher)
		},
			launcherSecret, servedOutcome(launcherSecret, policytest.ID(launcherSecret)), policy.ReasonOwnerTagMalformed, "served"},
		{"service_accounts", func(c *policy.Configuration) { c.ServiceAccounts = map[string]string{devBoundSecret: loaderDevAccount} },
			devBoundSecret, servedOutcome(devBoundSecret, policytest.ID(devBoundSecret)), "served", policy.ReasonRequestersNotOwner},
		{"service_accounts_minted", func(c *policy.Configuration) { c.ServiceAccounts = map[string]string{devBoundSecret: loaderDevAccount} },
			"the minters' binding of " + devBoundSecret, mintOutcome,
			policy.TypeGoogleServiceAccount + " unbound, " + policy.TypeAnthropicFederation + " unbound",
			policy.TypeGoogleServiceAccount + " bound to " + loaderDevAccount + ", " + policy.TypeAnthropicFederation + " bound to " + loaderDevAccount},
		{"project_checks", func(c *policy.Configuration) { c.ProjectChecks = true },
			projectSecret, servedOutcome(projectSecret, policytest.ID(projectSecret)), policy.ReasonProjectUnchecked, "served"},
		{"uppercase_names_off", func(c *policy.Configuration) { c.UppercaseNamesOff = true },
			uppercaseSecret, servedOutcome(uppercaseSecret, policytest.ID(uppercaseSecret)), "served", policy.ReasonNameMalformed},
		{"github_app_field_requesters", func(c *policy.Configuration) { c.GitHubAppFieldRequesters = []string{loaderPerson} },
			"the github_app field's answer for " + appSecret, gitHubFieldOutcome, "refused by the requesters", "granted"},
		{"github_app_field_secrets", func(c *policy.Configuration) { c.GitHubAppFieldSecrets = []string{} },
			"the github_app field's answer for " + appSecret, gitHubFieldOutcome, "refused by the requesters", "refused by the secrets"},
		{"azure_login_secret", func(c *policy.Configuration) { c.AzureLoginSecret = azureSecret },
			"the azure-login minter's answer for " + azureSecret, azureLoginOutcome, "its own ServiceAccount", "the projected token's secret"},
		{"service_account_mint_sources", func(c *policy.Configuration) {
			c.GoogleMintSources = map[string]string{devBoundSecret: loaderMintSource}
		},
			"the request machine's minting source of " + devBoundSecret, mintSourceOutcome, "none", loaderMintSource},
	}
	boot, baseDigest := bootConfiguration(t, base)
	for _, row := range rows {
		if got := row.outcome(t, boot); got != row.before {
			t.Errorf("under the loaded configuration %s is %s, want %s", row.subject, got, row.before)
		}
	}
	for _, row := range rows {
		t.Run(row.input, func(t *testing.T) {
			t.Parallel()
			cfg := base
			row.change(&cfg.PolicyConfiguration)
			boot, digest := bootConfiguration(t, cfg)
			if digest == baseDigest {
				t.Fatalf("a changed %s left the configuration digest %s", row.input, digest)
			}
			if got := row.outcome(t, boot); got != row.changed {
				t.Fatalf("with %s changed, the head carries the changed configuration's digest and %s is %s, want %s", row.input, row.subject, got, row.changed)
			}
		})
	}
}

// TestTheBrokersLoaderRefusesAOneLiveTokenAccountAsAMintSource: the broker's own loader
// (policyLoader) runs with BROKER_SERVICE_ACCOUNT_MINT_SOURCES as a member of its configuration,
// so a name whose minting source is a one-live-token secret's account is refused at the first
// load, and the configuration's digest differs from the one without it. The control: the same
// configuration with no minting source serves the name.
func TestTheBrokersLoaderRefusesAOneLiveTokenAccountAsAMintSource(t *testing.T) {
	t.Parallel()
	const protected, target = "robot-1@example-project.iam.gserviceaccount.com", "robot-2@example-project.iam.gserviceaccount.com"
	tagged := policytest.TypeSecret("GCP_TAGGED", loaderPerson, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+protected+`"}`)
	tagged.Tags[policy.TagOneLiveToken] = "true"
	reader := policytest.TypeSecret("GCP_READER", loaderPerson, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+target+`"}`)
	digests := map[string]bool{}
	for _, mintSources := range []map[string]string{nil, {"GCP_READER": protected}} {
		var cfg config.Config
		cfg.PolicyConfiguration = policy.Configuration{Prefix: policytest.Prefix, ServiceAccounts: map[string]string{"GCP_TAGGED": protected, "GCP_READER": target}, GoogleMintSources: mintSources}
		_, digest, err := cfg.PolicyConfiguration.Descriptor()
		if err != nil {
			t.Fatal(err)
		}
		digests[digest] = true
		current, err := policy.NewCurrentOn(t.Context(), policyLoader(cfg, nil, memory.New(tagged, reader), policy.Profiles{}, metrics.New(), nil, secrets.GitHubApp{}), time.Hour, nil)
		if err != nil {
			t.Fatal(err)
		}
		set := current.Get()
		_, served := set.Secrets["GCP_READER"]
		refusal := set.Refused[policytest.ID("GCP_READER")]
		if mintSources == nil && (!served || refusal.Reason != "") {
			t.Errorf("with no minting source GCP_READER served = %t, refusal %+v; want it served", served, refusal)
		}
		if mintSources != nil && (served || refusal.Reason != policy.ReasonOneLiveTokenMintSource) {
			t.Errorf("with GCP_READER minting through %s GCP_READER served = %t, refusal %+v; want %s", protected, served, refusal, policy.ReasonOneLiveTokenMintSource)
		}
	}
	if len(digests) != 2 {
		t.Errorf("the configurations with and without the minting source have %d configuration digests; want 2", len(digests))
	}
}
