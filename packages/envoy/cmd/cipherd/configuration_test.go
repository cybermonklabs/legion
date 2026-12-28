package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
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
	return bootPolicy(t, cfg, loaderSecrets(), policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile(appSecret))))
}

// bootPolicy boots cfg over a database of its own, with the secrets of secretStore and profiles.
func bootPolicy(t *testing.T, cfg config.Config, secretStore *memory.Store, profiles policy.Profiles) (configurationBoot, string) {
	t.Helper()
	st := storetest.Open(t)
	current, err := policy.NewCurrent(t.Context(), policyLoader(cfg, st, secretStore, profiles, metrics.New(), nil, secrets.GitHubApp{}, nil, func(string) string { return "" }), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// The head is the first revision of an empty database, from a file without the opt-in, so it
	// holds the digest at the version of the release before the policy store.
	_, digest, err := cfg.PolicyConfiguration.DescriptorOf(policytest.MainDescriptorVersion)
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

// askGitHubAppField asks b's request route for app with the github_app field, as a session of person.
func askGitHubAppField(t *testing.T, b configurationBoot, app, person string, narrowing requests.GitHubAppNarrowing) (requests.Request, error) {
	t.Helper()
	enrollment, key := ciphertest.InsertSession(t, b.st.Pool, person)
	compact, err := record.Sign(key, b.cfg.PublicURL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: app, Actions: []string{"inject"}}},
		"release the App an earlier client names", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return b.machine.CreateNarrowed(t.Context(), ciphertest.Principal(t, b.machine, enrollment), compact, "", narrowing, "")
}

func gitHubFieldOutcome(t *testing.T, b configurationBoot) string {
	t.Helper()
	req, err := askGitHubAppField(t, b, appSecret, loaderPerson, requests.GitHubAppNarrowing{Owner: "ada", ReadOnly: true})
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
