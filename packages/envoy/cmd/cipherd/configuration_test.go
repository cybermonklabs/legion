package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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

// TestTwoBrokersOnOneDatabaseEachCommitUnderTheirOwnPolicyHead starts two brokers of two
// BROKER_PUBLIC_URLs on one database, whose policy settings differ as each row says: both start,
// each adopts a head of its own revision and configuration, and a replica of the first, at its
// address and with its settings, adopts the first's revision. The github_app_field_lists row is
// the pair a deployment runs while it moves its callers to a second broker: the first answers an
// earlier client's github_app field for the person and the App its two lists name, and the second
// names none.
func TestTwoBrokersOnOneDatabaseEachCommitUnderTheirOwnPolicyHead(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, row := range []struct {
		name          string
		first, second []string
	}{
		{"github_app_field_lists", []string{"BROKER_GITHUB_APP_FIELD_REQUESTERS=" + loaderPerson, "BROKER_GITHUB_APP_FIELD_SECRETS=" + appSecret}, nil},
		{"signin", nil, signInOffEnv()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, memory := storetest.URL(t), emptyMemoryFile(t)
			env := func(publicURL string, settings []string) []string {
				return append(configurationBrokerEnv(t, database, withSettings(map[string]string{
					"BROKER_MEMORY_SECRETS_FILE": memory,
					"BROKER_PUBLIC_URL":          publicURL,
				})), settings...)
			}
			firstEnv, secondEnv := env("http://127.0.0.1:0", row.first), env("http://localhost:0", row.second)
			first := startBroker(t, brokerOptions{Binary: binary, Env: firstEnv})
			second := startBroker(t, brokerOptions{Binary: binary, Env: secondEnv})
			firstHead, secondHead := adoptedIdentity(t, first), adoptedIdentity(t, second)
			if firstHead.Revision == secondHead.Revision || firstHead.ConfigurationDigest == secondHead.ConfigurationDigest {
				t.Fatalf("the two brokers adopted one revision or one configuration: first %+v, second %+v", firstHead, secondHead)
			}
			replica := startBroker(t, brokerOptions{Binary: binary, Env: firstEnv})
			if got := adoptedIdentity(t, replica); got.Revision != firstHead.Revision || got.ConfigurationDigest != firstHead.ConfigurationDigest {
				t.Fatalf("the first broker's replica adopted %+v, want the first broker's head %+v", got, firstHead)
			}
			for _, broker := range []*brokerProcess{first, second, replica} {
				requireHealthy(t, broker.Addr)
			}
		})
	}
}

// The fixtures of TestTheBootServesUnderItsConfigurationsDigest, each the subject of an input the
// boot reads from its configuration: otherPrefixSecret is stored under loaderOtherPrefix,
// launcherSecret is owned by the service loaderLauncher, which BROKER_SERVICES does not register,
// devBoundSecret lists the registered service loaderWorker among its requesters and stores an
// account other than loaderDevAccount, projectSecret carries a dispatch-project tag,
// uppercaseSecret has an uppercase name, appSecret is a shared github-app secret served
// through its own profile, which loaderPerson's session asks for through the github_app field,
// and azureSecret is the name an azure-login mint is asked for (its MintRequest's Source), a name
// that is also a ServiceAccount's; no store holds it.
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

// otherPrefixID is the name in the store of otherPrefixSecret: its slug under loaderOtherPrefix.
var otherPrefixID = loaderOtherPrefix + strings.TrimPrefix(policytest.ID(otherPrefixSecret), policytest.Prefix)

// loaderSecrets is a store of the six stored secrets of the constants above (otherPrefixSecret,
// launcherSecret, devBoundSecret, projectSecret, uppercaseSecret and appSecret), each as its input
// needs it.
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

// configurationBoot is one boot of the broker from cfg, as main builds it: its store keyed by the
// broker cfg configures (policyBroker), the policy its loader's first load published
// (policyLoader), and the request machine over that policy (newRequestMachine).
type configurationBoot struct {
	cfg     config.Config
	st      *store.Store
	current *policy.Current
	machine *requests.Machine
}

// bootConfiguration is bootConfigurationOn a database of its own.
func bootConfiguration(t *testing.T, cfg config.Config) (configurationBoot, string) {
	t.Helper()
	return bootConfigurationOn(t, cfg, storetest.URL(t))
}

// bootConfigurationOn boots cfg on the database at databaseURL over loaderSecrets, with
// appSecret's own profile as the profiles file, and fails t unless the head the first load commits
// carries the digest of cfg.PolicyConfiguration (policy.Configuration.Descriptor), which it
// answers beside the boot.
func bootConfigurationOn(t *testing.T, cfg config.Config, databaseURL string) (configurationBoot, string) {
	t.Helper()
	st, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.PolicyBroker = policyBroker(cfg)
	secretStore := loaderSecrets()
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
	return configurationBoot{cfg: cfg, st: st, current: current, machine: newRequestMachine(cfg, st, current, secretStore, fresh, nil, nil, nil, nil, nil)}, digest
}

// servedOutcome is what the boot's policy does with the secret a session asks for as name, stored
// under id: "served", the reason it is refused, or "absent".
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

// mintOutcome is what the boot's google-service-account and anthropic-federation minters answer a
// mint of devBoundSecret, each refused before any call is made: "unbound" where the configuration
// binds no account to it, and "bound to <account>" where it binds one its stored value does not
// name.
func mintOutcome(t *testing.T, b configurationBoot) string {
	var answers []string
	for _, secretType := range []string{policy.TypeGoogleServiceAccount, policy.TypeAnthropicFederation} {
		_, err := b.machine.Minters[secretType](t.Context(), secrets.MintRequest{Name: devBoundSecret, Source: devBoundSecret, Type: secretType, HumanTier: true, Value: policytest.TypeValue(secretType)})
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

// azureLoginOutcome is what the boot's azure-login minter answers an agent-tier mint of
// azureSecret, refused before any file or cluster is read: "the projected token's secret" where
// the configuration names azureSecret in BROKER_AZURE_LOGIN_SECRET, whose token only a human-tier
// release gets, and "its own ServiceAccount" where it names none, so the minter asks for that
// ServiceAccount's token and, with no BROKER_AZURE_ISSUER, refuses.
func azureLoginOutcome(t *testing.T, b configurationBoot) string {
	_, err := b.machine.Minters[policy.TypeAzureLogin](t.Context(), secrets.MintRequest{Name: azureSecret, Source: azureSecret, Type: policy.TypeAzureLogin, Value: policytest.TypeValue(policy.TypeAzureLogin)})
	switch {
	case errors.Is(err, secrets.ErrMintRefused) && strings.Contains(err.Error(), "requires the configured human-tier secret"):
		return "the projected token's secret"
	case errors.Is(err, secrets.ErrMintRefused) && strings.Contains(err.Error(), "only while BROKER_AZURE_ISSUER names the cluster's issuer"):
		return "its own ServiceAccount"
	}
	return fmt.Sprint(err)
}

// gitHubFieldOutcome is the boot's request machine's answer to a session of loaderPerson asking
// for appSecret through the github_app field (CreateNarrowed): "granted", or which of the field's
// two lists refused it.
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
	req, err := b.machine.CreateNarrowed(t.Context(), enrollment, compact, "", requests.GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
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

// TestTheBootServesUnderItsConfigurationsDigest boots the broker as main does from config.Load's
// configuration on a database of its own (bootConfiguration): the head its loader commits
// carries the digest of cfg.PolicyConfiguration, and the policy, the minters and the request
// machine answer as that configuration says. Each row then changes one input the boot reads, in
// cfg.PolicyConfiguration alone, and boots again on a database of its own: the head carries the
// changed configuration's digest, which is another, and what that input decides - a secret the
// policy serves, the account the service-account minters are bound to, the github_app field's
// answer, the secret the azure-login minter gives the broker's projected token - changes as the
// changed configuration says.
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

// TestTwoBrokersOnOneDatabaseEachAnswerTheGitHubFieldByTheirOwnLists boots two brokers of two
// BROKER_PUBLIC_URLs on one database, as main boots each (bootConfigurationOn): both name appSecret
// in BROKER_GITHUB_APP_FIELD_SECRETS, and the first names loaderPerson in
// BROKER_GITHUB_APP_FIELD_REQUESTERS while the second names nobody, as a deployment's two brokers
// do while it moves its callers from the first to the second. Both boots commit a head of their
// own, each of its own configuration's digest, and the second's commit leaves the first's head as
// it was. Each request machine then answers a session of loaderPerson asking for appSecret through
// the github_app field under its own head and by its own lists: the first grants it, and the second
// refuses it by its requesters, as each does on a database of its own
// (TestTheBootServesUnderItsConfigurationsDigest).
func TestTwoBrokersOnOneDatabaseEachAnswerTheGitHubFieldByTheirOwnLists(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"BROKER_DATABASE_URL":             "postgres://unused",
		"BROKER_SECRETS_STORE":            memory.Name,
		"BROKER_SECRETS_PREFIX":           policytest.Prefix,
		"BROKER_MEMORY_SECRETS_FILE":      "/fixture/values-never-opened.json",
		"BROKER_SERVICES":                 loaderWorker + "=system:serviceaccount:fixture:worker",
		"BROKER_SIGNIN":                   "off",
		"BROKER_GITHUB_APP_FIELD_SECRETS": appSecret,
	}
	load := func(publicURL, requesters string) config.Config {
		values := maps.Clone(settings)
		values["BROKER_PUBLIC_URL"], values["BROKER_GITHUB_APP_FIELD_REQUESTERS"] = publicURL, requesters
		cfg, err := config.Load(func(name string) string { return values[name] })
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	database := storetest.URL(t)
	first, firstDigest := bootConfigurationOn(t, load("http://127.0.0.1:0", loaderPerson), database)
	firstHead := first.current.Get().Head
	second, secondDigest := bootConfigurationOn(t, load("http://localhost:0", ""), database)
	secondHead := second.current.Get().Head
	if firstDigest == secondDigest || firstHead.Revision == secondHead.Revision {
		t.Fatalf("the two brokers committed revisions %d and %d of digests %s and %s; want a revision of each one's own, of its own configuration",
			firstHead.Revision, secondHead.Revision, firstDigest, secondDigest)
	}
	if head, err := first.st.PolicyIdentity(t.Context()); err != nil || head.Revision != firstHead.Revision || head.ConfigurationDigest != firstDigest {
		t.Fatalf("after the second broker's boot the first broker's head is %+v (%v); want its own revision %d of %s", head, err, firstHead.Revision, firstDigest)
	}
	for _, broker := range []struct {
		name string
		boot configurationBoot
		want string
	}{{"the first broker", first, "granted"}, {"the second broker", second, "refused by the requesters"}} {
		if got := gitHubFieldOutcome(t, broker.boot); got != broker.want {
			t.Errorf("%s answers the github_app field for %s: %s; want %s", broker.name, appSecret, got, broker.want)
		}
	}
}
