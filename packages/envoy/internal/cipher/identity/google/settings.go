package google

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

var (
	_ identity.ProviderConfig     = Config{}
	_ identity.SharingConfig      = Config{}
	_ identity.ServingConfig      = Config{}
	_ identity.CheckingConfig     = Config{}
	_ identity.MentioningConfig   = Config{}
	_ identity.ServicingConfig    = Config{}
	_ identity.NATSAudienceConfig = Config{}
	_ identity.LoggingConfig      = Config{}
	_ identity.IssuerNamingConfig = Config{}
)

const AccountTag = "google:"

const AccountForm = AccountTag + "<service account email>"

const DefaultIssuer = "https://accounts.google.com"

const googleIDPart = `[a-z][a-z0-9-]{4,28}[a-z0-9]`

var projectIDPattern = regexp.MustCompile(`^` + googleIDPart + `$`)

var serviceAccountPattern = regexp.MustCompile(`^` + googleIDPart + `@` + googleIDPart + `\.iam\.gserviceaccount\.com$`)

var defaultServiceAccountPattern = regexp.MustCompile(`^([0-9]+-compute@developer|` + googleIDPart + `@appspot)\.gserviceaccount\.com$`)

var instancePatternChars = regexp.MustCompile(`^[a-z0-9*?\[\]^-]+$`)

// BROKER_VM_PROJECTS: the Google Cloud project each pinned account's machines run in,
// whitespace-separated <service account email>=<project id> entries, at most one per account
// BROKER_VM_SERVICES lists and none for any other account. An account named here is named in
// BROKER_VM_INSTANCES too, or the boot is refused: half a pin says nothing clear about which
// machines an entry means. Keyed by account. Needs BROKER_GOOGLE_OIDC_AUDIENCE. Unset, it is
// empty, so every listed account takes a machine wherever it runs — including one whose token
// carries no Compute Engine claims at all, which is what a token minted through a workload
// identity pool and a token from a Kubernetes pod's metadata server both carry.

// BROKER_VM_INSTANCES: the names each pinned account's machines may have,
// whitespace-separated <service account email>=<instance-name glob> entries, at most one per
// account BROKER_VM_SERVICES lists and none for any other account. The glob is Go's path.Match
// syntax (*, ?, and [...] classes, negated with ^) over the characters of an instance name, such
// as example-vm-*. An account named here is named in BROKER_VM_PROJECTS too, or the boot is
// refused. Keyed by account. Needs BROKER_GOOGLE_OIDC_AUDIENCE. Unset, it is empty, so no
// account is pinned.

func LoadConfig(getenv func(string) string) (Config, error) {
	return loadConfigWithPilot(getenv, func() (ServiceBindings, error) { return ParseServiceBindings(getenv) })
}

func loadConfig(getenv func(string) string, bindings func() (ServiceBindings, error)) (Config, error) {
	c := Config{
		Issuer:         orDefault(strings.TrimSpace(getenv("BROKER_GOOGLE_OIDC_ISSUER")), DefaultIssuer),
		Audience:       strings.TrimSpace(getenv("BROKER_GOOGLE_OIDC_AUDIENCE")),
		PersonAudience: strings.TrimSpace(getenv("BROKER_SIGNIN_DEVICE_AUDIENCE")),
		NATSAudience:   strings.TrimSpace(getenv("BROKER_NATS_GOOGLE_AUDIENCE")),
	}
	if err := oidc.IssuerRefusal("BROKER_GOOGLE_OIDC_ISSUER", c.Issuer); err != nil {
		return Config{}, err
	}
	if c.Audience == "" {
		for _, setting := range []string{"BROKER_VM_SERVICES", "BROKER_VM_PROJECTS", "BROKER_VM_INSTANCES", "BROKER_VM_EXCHANGE_ACCOUNTS", "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", "BROKER_SIGNIN_DEVICE_AUDIENCE"} {
			if strings.TrimSpace(getenv(setting)) != "" {
				return Config{}, fmt.Errorf("%s needs BROKER_GOOGLE_OIDC_AUDIENCE, whose Google identity tokens it configures", setting)
			}
		}
	}
	parsed, err := bindings()
	if err != nil {
		return Config{}, err
	}
	services := parsed.entries
	if c.PersonAudience != "" && len(services) == 0 {
		return Config{}, fmt.Errorf("BROKER_SIGNIN_DEVICE_AUDIENCE needs BROKER_VM_SERVICES: a person's device sign-in requires a listed machine's Google identity token as its actor")
	}
	for _, entry := range services {
		if c.ServicesByAccount == nil {
			c.ServicesByAccount = map[string]string{}
		}
		c.ServicesByAccount[entry.account] = entry.service
	}
	projects, err := parseAccountValues("BROKER_VM_PROJECTS", getenv("BROKER_VM_PROJECTS"), "project id", projectIDPattern.MatchString)
	if err != nil {
		return Config{}, err
	}
	instances, err := parseAccountValues("BROKER_VM_INSTANCES", getenv("BROKER_VM_INSTANCES"), "instance-name glob", validInstancePattern)
	if err != nil {
		return Config{}, err
	}
	pinnedProjects, err := accountMap("BROKER_VM_PROJECTS", projects, c.ServicesByAccount)
	if err != nil {
		return Config{}, err
	}
	pinnedInstances, err := accountMap("BROKER_VM_INSTANCES", instances, c.ServicesByAccount)
	if err != nil {
		return Config{}, err
	}
	grants, err := parseExchangeGrants("BROKER_VM_EXCHANGE_ACCOUNTS", getenv("BROKER_VM_EXCHANGE_ACCOUNTS"))
	if err != nil {
		return Config{}, err
	}
	granted := map[string]exchangeGrant{}
	for _, grant := range grants {
		if _, listed := c.ServicesByAccount[grant.account]; !listed {
			return Config{}, fmt.Errorf("BROKER_VM_EXCHANGE_ACCOUNTS names %s, got %q, but BROKER_VM_SERVICES does not list it; a person and a project are given to a listed VM account", grant.account, grant.text)
		}
		granted[grant.account] = grant
	}
	jobGrants, err := exchange.ParseJobEntries("BROKER_VM_EXCHANGE_JOB_ACCOUNTS", getenv("BROKER_VM_EXCHANGE_JOB_ACCOUNTS"), "<service account email>=<projects>[=<session>]", AccountRefusal)
	if err != nil {
		return Config{}, err
	}
	jobGranted := map[string]exchange.JobEntry{}
	for _, grant := range jobGrants {
		if _, listed := c.ServicesByAccount[grant.Account]; !listed {
			return Config{}, fmt.Errorf("BROKER_VM_EXCHANGE_JOB_ACCOUNTS names %s, got %q, but BROKER_VM_SERVICES does not list it; a job's projects are given to a listed VM account", grant.Account, grant.Text)
		}
		if person, named := granted[grant.Account]; named {
			return Config{}, fmt.Errorf("BROKER_VM_EXCHANGE_JOB_ACCOUNTS and BROKER_VM_EXCHANGE_ACCOUNTS both name the service account %s, got %q and %q; one account has one answer, a token that acts for its person or a job's that names none, so name it in one of them", grant.Account, grant.Text, person.text)
		}
		jobGranted[grant.Account] = grant
	}
	for _, entry := range services {
		project, pinnedProject := pinnedProjects[entry.account]
		instance, pinnedInstance := pinnedInstances[entry.account]
		if pinnedProject != pinnedInstance {
			named, missing := "BROKER_VM_PROJECTS", "BROKER_VM_INSTANCES"
			if pinnedInstance {
				named, missing = missing, named
			}
			return Config{}, fmt.Errorf("%s names %s but %s does not, got %q: an account is pinned to a Compute Engine project and an instance-name pattern together, or to neither, so that which machines it takes is clear", named, entry.account, missing, entry.text)
		}
		machine := GoogleEntry{Account: entry.account, Service: entry.service, CloudProject: project, Instance: instance}
		if grant, found := granted[entry.account]; found {
			machine.Project, machine.Person, machine.Session = grant.project, grant.person, grant.session
		}
		if grant, found := jobGranted[entry.account]; found {
			machine.Job, machine.Session = grant.Job, grant.Session
		}
		c.Machines = append(c.Machines, machine)
	}
	return c, nil
}

func (c Config) Serves(use identity.Use, site identity.Site) error {
	switch {
	case use == identity.UseAPI && c.Audience == "" && site.Edge:
		return fmt.Errorf("%s entry %q names a Google service account as an edge listener, which needs BROKER_GOOGLE_OIDC_AUDIENCE, the audience its Google identity token must carry", site.Setting, site.Entry)
	case use == identity.UseAPI && c.Audience == "":
		return fmt.Errorf("%s names a Google service account, which needs BROKER_GOOGLE_OIDC_AUDIENCE, the audience its caller's Google identity token must carry", site.Setting)
	case use == identity.UseNATS && c.NATSAudience == "":
		return fmt.Errorf("%s lists %s, a Google account, and BROKER_NATS_GOOGLE_AUDIENCE is unset, so its token could not be verified", site.Setting, site.Entry)
	}
	return nil
}

func (c Config) Check() error {
	if c.Audience != "" && !c.NamedAsCaller && len(c.ServicesByAccount) == 0 && c.ActorPilot == nil {
		return fmt.Errorf("BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller: a google: entry in BROKER_API_ACCOUNTS or BROKER_NATS_HOLD_READERS, a VM service in BROKER_VM_SERVICES or a google: edge-listener entry in BROKER_NATS_SERVICES; with none, no Google identity token for that audience could ever be accepted")
	}
	return nil
}

func (c Config) Mentions(account identity.Account) []identity.Mention {
	if account.Kind != Kind {
		return nil
	}
	var mentions []identity.Mention
	for _, entry := range c.Machines {
		if entry.Account != account.Address {
			continue
		}
		if entry.Job.Listed() {
			mentions = append(mentions, identity.Mention{Variable: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", Service: entry.Service, Job: entry.Job})
			continue
		}
		setting := "BROKER_VM_EXCHANGE_ACCOUNTS"
		if c.ActorPilot != nil && c.ActorPilot.Account == entry.Account {
			setting = actorPilotSetting
		}
		mentions = append(mentions, identity.Mention{Variable: setting, Person: entry.Person, Service: entry.Service})
	}
	return mentions
}

func (c Config) Services() []string {
	return slices.Compact(slices.Sorted(maps.Values(c.ServicesByAccount)))
}

// MachineServices is what the exchange policy lists each machine's account for, the actor pilot's
// among them.
func (c Config) MachineServices() map[string]string {
	services := make(map[string]string, len(c.Machines))
	for _, entry := range c.Machines {
		services[entry.Account] = entry.Service
	}
	return services
}

func (c Config) WithMachinesOf(next identity.ProviderConfig) (merged identity.ProviderConfig, left []string) {
	other, ok := next.(Config)
	if !ok {
		return c, nil
	}
	c.Machines = slices.Clone(c.Machines)
	for _, entry := range other.Machines {
		if slices.ContainsFunc(c.Machines, func(held GoogleEntry) bool { return held.Account == entry.Account }) {
			continue
		}
		if entry.Session != "" && slices.ContainsFunc(c.Machines, func(held GoogleEntry) bool { return held.Session == entry.Session }) {
			left = append(left, entry.Account)
			continue
		}
		c.Machines = append(c.Machines, entry)
	}
	return c, left
}

func ParseAccount(setting, text, account string) (identity.Account, bool, error) {
	address, tagged := strings.CutPrefix(account, AccountTag)
	if !tagged {
		return identity.Account{}, false, nil
	}
	if err := AccountRefusal(setting, text, address); err != nil {
		return identity.Account{}, true, err
	}
	return identity.Account{Kind: Kind, Address: address}, true, nil
}

func AccountRefusal(setting, text, account string) error {
	switch {
	case account != strings.ToLower(account) && serviceAccountPattern.MatchString(strings.ToLower(account)):
		return fmt.Errorf("%s names a service account with capital letters, got %q: a Google identity token carries the address in lowercase, so write it in lowercase", setting, text)
	case defaultServiceAccountPattern.MatchString(account):
		return fmt.Errorf("%s names a project's default service account, got %q: the project's workloads run as it by default, so it proves nothing about which VMs are a service's; name a dedicated account", setting, text)
	case secrets.IsServiceAgent(account):
		return fmt.Errorf("%s names a Google-managed service agent, got %q: Google's own services run as it, never a VM; name a dedicated account", setting, text)
	case !serviceAccountPattern.MatchString(account):
		return fmt.Errorf("%s must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got %q", setting, text)
	}
	return nil
}

type serviceAccountEntry struct{ service, account, text string }

func parseServiceAccounts(setting, value string) ([]serviceAccountEntry, error) {
	var entries []serviceAccountEntry
	seen := map[string]string{}
	for _, text := range strings.Fields(value) {
		service, account, ok := strings.Cut(text, "=")
		if !ok || !record.ValidService(service) || service == policy.OwnerShared {
			return nil, fmt.Errorf("%s must be <service>=<service account email> entries, each service lowercase letters, digits and hyphens, at most 64, not %s, got %q", setting, policy.OwnerShared, text)
		}
		if err := AccountRefusal(setting, text, account); err != nil {
			return nil, err
		}
		if other, twice := seen[account]; twice {
			if other == service {
				return nil, fmt.Errorf("%s names the service account %s twice for %q; each account proves one service, so name it once", setting, account, service)
			}
			return nil, fmt.Errorf("%s names the service account %s for both %q and %q; each account proves one service, so name it once", setting, account, other, service)
		}
		seen[account] = service
		entries = append(entries, serviceAccountEntry{service: service, account: account, text: text})
	}
	return entries, nil
}

type accountValue struct{ account, value, text string }

func parseAccountValues(setting, value, kind string, valid func(string) bool) ([]accountValue, error) {
	var entries []accountValue
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		account, attribute, ok := strings.Cut(text, "=")
		if !ok || !valid(attribute) {
			return nil, fmt.Errorf("%s must be <service account email>=<%s> entries, got %q", setting, kind, text)
		}
		if err := AccountRefusal(setting, text, account); err != nil {
			return nil, err
		}
		if seen[account] {
			return nil, fmt.Errorf("%s names the service account %s twice; each account has one %s, so name it once", setting, account, kind)
		}
		seen[account] = true
		entries = append(entries, accountValue{account: account, value: attribute, text: text})
	}
	return entries, nil
}

func validInstancePattern(pattern string) bool {
	_, err := path.Match(pattern, "")
	return instancePatternChars.MatchString(pattern) && strings.Count(pattern, "^") == strings.Count(pattern, "[^") && err == nil
}

func accountMap(setting string, entries []accountValue, services map[string]string) (map[string]string, error) {
	var values map[string]string
	for _, entry := range entries {
		if _, listed := services[entry.account]; !listed {
			return nil, fmt.Errorf("%s names %s, got %q, but BROKER_VM_SERVICES does not list it; a project or instance entry must name a listed VM account", setting, entry.account, entry.text)
		}
		if values == nil {
			values = map[string]string{}
		}
		values[entry.account] = entry.value
	}
	return values, nil
}

type exchangeGrant struct{ account, project, person, session, text string }

func parseExchangeGrants(setting, value string) ([]exchangeGrant, error) {
	var grants []exchangeGrant
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields, ok := exchange.EntryFields(text, 4)
		if !ok || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return nil, fmt.Errorf("%s must be <service account email>=<project>=<person>[=<session>] entries, the session everything after the third =, got %q", setting, text)
		}
		if err := AccountRefusal(setting, text, fields[0]); err != nil {
			return nil, err
		}
		if seen[fields[0]] {
			return nil, fmt.Errorf("%s names the service account %s twice; one account writes as one identity, so name it once", setting, fields[0])
		}
		seen[fields[0]] = true
		grants = append(grants, exchangeGrant{account: fields[0], project: fields[1], person: fields[2], session: fields[3], text: text})
	}
	return grants, nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func (c Config) Open(_ context.Context, keys identity.Keys) (identity.Opened, error) {
	if c.Exchanges() || c.NATSAudience != "" {
		var err error
		if c.Keys, err = keys(c.Issuer); err != nil {
			return identity.Opened{}, err
		}
	}
	p, err := New(c)
	if err != nil {
		return identity.Opened{}, err
	}
	built := identity.Opened{Provider: p, Callers: map[identity.Use]identity.CallerVerifier{}, Settings: settingsfields.Of(p.Settings())}
	if c.Audience != "" {
		built.Callers[identity.UseAPI] = p.CallerVerifier([]string{c.Audience})
	}
	if c.NATSAudience != "" {
		built.Callers[identity.UseNATS] = p.CallerVerifier([]string{c.NATSAudience})
	}
	return built, nil
}

func (c Config) ExchangeListings() ([]exchange.Listing, error) {
	provider, err := New(c)
	if err != nil {
		return nil, err
	}
	return provider.Listings(), nil
}

func (c Config) EntryIssuers(setting, text, names string) ([]string, error) {
	if names != "" {
		return nil, fmt.Errorf("%s names an issuer on a Google account, got %q: Google issues that account's token, so name none", setting, text)
	}
	return nil, nil
}

func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.SignInDomain = shared.SignInDomain
	c.NamedAsCaller = shared.Callers[Kind]
	return c
}

func (c Config) Exchanges() bool { return c.exchangeAudience() != "" }

func (c Config) ExchangeFields() []any {
	jobs := 0
	for _, entry := range c.Machines {
		if entry.Job.Listed() {
			jobs++
		}
	}
	return []any{"machines", len(c.Machines), "job_machines", jobs}
}

func (c Config) NATSAudienceSet() bool { return c.NATSAudience != "" }

func (c Config) LogSettings() {
	if audience := c.exchangeAudience(); audience != "" {
		slog.Info("google machine identity", "issuer", redact.URL(c.Issuer), "audience", audience,
			"services", strings.Join(c.Services(), ","), "fleets", len(c.Machines))
	}
	if c.PersonAudience != "" {
		slog.Info("google person sign-in", "issuer", redact.URL(c.Issuer), "audience", c.PersonAudience, "domain", c.SignInDomain)
	}
}
