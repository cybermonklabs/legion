// Package boot is the broker's registry of caller identity providers: one file per provider,
// behind the build tag !cipher_no_<kind>, registers how that provider reads its own BROKER_*
// variables and how it is built from them, Load reads every provider's settings, and Open builds
// the identity.Registry cmd/cipherd verifies every caller token through. A provider package never
// registers itself: this directory lists the providers of a build, and a build tag removes one.
//
// It imports no configuration package: internal/cipher/config reads its own settings through
// Load and holds the answer whole (config.Config.Identity), so nothing here reads a variable a
// provider does not own.
package boot

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/oidc"
)

// KeysFunc reads an issuer's published key set at boot, a failed read refusing the boot:
// oidc.NewKeys in production, a seam for a test that must not reach a real issuer.
type KeysFunc func(ctx context.Context, issuer string) (*oidc.Keys, error)

// Boot is what Open built: the registry, the pod verifiers enrollment and the pod-session
// registration route read, and the providers' fields of GET /v1/settings.
type Boot struct {
	Registry *identity.Registry
	// Pods verifies a pod's enrollment token and a service's login token at the pod provider's
	// own audience; nil on a broker told about no cluster.
	Pods identity.PodVerifier
	// PodRegistration verifies a registration's pod token at BROKER_POD_REGISTRATION_AUDIENCE,
	// against the issuer its iss names, on the key sets Pods reads; nil on a broker with no such
	// audience.
	PodRegistration identity.PodVerifier
	// Issuers is the pod provider's issuers, BROKER_K8S_OIDC_ISSUER's in its order: what the
	// enrollment service and the request machine read the issuer a credential or an enrollment
	// records against (oidc.IssuerName); nil on a broker told about no cluster.
	Issuers []oidc.NamedIssuer
	// SettingsFields are the providers' own fields of GET /v1/settings, by JSON name, which the
	// broker merges with its store's (settingsfields.Merge); never nil.
	SettingsFields map[string]string
}

// Settings is every registered provider's own parsed configuration, as Load read it from the
// broker's environment: one value per kind, in rank order. config holds it whole and reads no
// variable of a provider's.
type Settings struct {
	// configs is each kind's own ProviderConfig, as its LoadConfig answered (ConfigOf reads
	// one).
	configs map[identity.Kind]identity.ProviderConfig
	// shared is what the broker's own settings know and a provider's variables do not, which
	// configOf hands each configuration that reads any of it on every question (identity.Shared,
	// identity.SharingConfig).
	shared identity.Shared
	// arm is the wait arm configOf hands each configuration that reads its issuers itself
	// (identity.ArmedConfig), as WithWaitArm set it.
	arm oidc.WaitArm
}

// entry is one provider's registration: its kind, its rank (the order the broker reads the
// providers' settings and asks Settings' questions in), its listingRank (the order the providers
// are built in and given to the registry), its own configuration as the broker reads one it was
// told nothing about (zero)
// and as its package reads the environment (load). parseAccount reads an account of this kind
// wherever the broker's settings name one, and accountForm is how such an account is written;
// parseServiceAccount, parsePodAccount and parsePodPrincipal are the pod provider's own readings,
// for settings outside its package that name a service's account, a pod's account or its principal.
// Every other question the broker asks a provider is a method of its configuration
// (identity.ProviderConfig and the optional interfaces beside it), so no question here names a
// provider's type.
type entry struct {
	kind identity.Kind
	rank int
	// listingRank is the order the providers are built in and given to the registry, which is
	// the order their listed identities join the exchange's policy: a pod's account entries and
	// read entries, then a workflow's, then a machine's. It decides which of two entries that
	// fix one session name a refusal names first. It is not rank: rank reads Google's settings
	// before GitHub's, and listingRank builds GitHub's provider before Google's.
	listingRank         int
	zero                func() identity.ProviderConfig
	load                func(getenv func(string) string) (identity.ProviderConfig, error)
	parseAccount        func(setting, text, account string) (identity.Account, bool, error)
	parsePodAccount     func(setting, text, account string) (string, error)
	parsePodPrincipal   func(setting, text, principal string) (string, error)
	parseServiceAccount func(setting, text, account string) (string, error)
	accountForm         string
	// bindingSettings, parseBindings and loadWithBindings are a provider's service bindings, the
	// part of its settings that registers policy services (identity.ServicingConfig):
	// bindingSettings are the settings parseBindings alone reads, and loadWithBindings is load
	// given that parse rather than a second one. A provider that registers no service leaves all
	// three empty.
	bindingSettings  []string
	parseBindings    func(getenv func(string) string) (Bindings, error)
	loadWithBindings func(getenv func(string) string, bindings Bindings) (identity.ProviderConfig, error)
}

// entries are the providers of this build, in rank order.
var entries []entry

// register adds a provider's entry; each per-kind file calls it once from its init.
func register(e entry) {
	// A provider whose settings name accounts is asked whether it serves a caller of one
	// (Settings.Serves) and which of its issuers an entry naming one takes (Settings.EntryIssuers);
	// one that names none is never asked.
	if _, serves := e.zero().(identity.ServingConfig); e.parseAccount != nil && !serves {
		panic("identity/boot: the " + string(e.kind) + " provider reads accounts and its configuration answers no Serves (identity.ServingConfig)")
	}
	if _, names := e.zero().(identity.IssuerNamingConfig); e.parseAccount != nil && !names {
		panic("identity/boot: the " + string(e.kind) + " provider reads accounts and its configuration answers no EntryIssuers (identity.IssuerNamingConfig)")
	}
	// A provider whose configuration registers services hands their parse to the policy
	// descriptor (LoadServiceBindings), so no registered service is left out of it.
	if _, servicing := e.zero().(identity.ServicingConfig); servicing && (e.parseBindings == nil || e.loadWithBindings == nil || len(e.bindingSettings) == 0) {
		panic("identity/boot: the " + string(e.kind) + " provider registers services (identity.ServicingConfig) and gives no service bindings (bindingSettings, parseBindings, loadWithBindings)")
	}
	entries = append(entries, e)
	slices.SortStableFunc(entries, func(a, b entry) int { return a.rank - b.rank })
}

// entriesByListing copies the registered entries into the order their listings join the
// exchange's policy, leaving the registered entries in settings rank order.
func entriesByListing() []entry {
	byListing := append([]entry(nil), entries...)
	slices.SortStableFunc(byListing, func(a, b entry) int { return a.listingRank - b.listingRank })
	return byListing
}

// Kinds is the kinds this build holds, in rank order.
func Kinds() []identity.Kind {
	kinds := make([]identity.Kind, len(entries))
	for i, e := range entries {
		kinds[i] = e.kind
	}
	return kinds
}

// Load reads every registered provider's own variables from getenv, in rank order, and answers
// them whole. Each refusal is the provider's own, in the words the broker refuses that setting
// with; the first provider that refuses stops the load, so a configuration with faults of two
// kinds is refused for the kubernetes one, then the google one, then github's.
func Load(getenv func(string) string) (Settings, error) {
	return LoadWithServiceBindings(getenv, ServiceBindings{})
}

// LoadWithServiceBindings is Load given the providers' service bindings already parsed
// (LoadServiceBindings), as config.Load gives the parse its policy descriptor read: each provider
// with bindings loads on them rather than parsing its binding settings again, keeping every other
// refusal, those that need an audience among them, in its order. A provider bindings holds nothing
// of loads as Load does.
func LoadWithServiceBindings(getenv func(string) string, bindings ServiceBindings) (Settings, error) {
	s := Settings{configs: make(map[identity.Kind]identity.ProviderConfig, len(entries))}
	for _, e := range entries {
		var cfg identity.ProviderConfig
		var err error
		if parsed, ok := bindings.byKind[e.kind]; ok {
			cfg, err = e.loadWithBindings(getenv, parsed)
		} else {
			cfg, err = e.load(getenv)
		}
		if err != nil {
			return Settings{}, err
		}
		s.configs[e.kind] = cfg
	}
	return s, nil
}

// WithShared is s carrying what config knows: the kinds its own settings name as callers, the
// sign-in domain, the NATS services and the profiles file. config stores it once, after it has
// read the sign-in domain, and every question asked afterwards reads a configuration carrying it;
// the providers' checks run earlier, on a copy carrying all of it but the domain (Check).
func (s Settings) WithShared(shared identity.Shared) Settings {
	s.shared = shared
	return s
}

// WithPersonPods is s carrying persons as the broker's decision of whom a person's pod acts for
// (identity.Shared.PersonPods). cipherd calls it with the decision enrollment reads, just before
// it opens the providers, so the token exchange of a person's pod and that pod's login and
// enrollment ask one decision.
func (s Settings) WithPersonPods(persons identity.PersonPods) Settings {
	s.shared.PersonPods = persons
	return s
}

// WithWaitArm is s with arm as the wait arm of each provider that reads its issuers itself
// (identity.ArmedConfig, oidc.WithWaitArm), handed over as WithShared hands over what config
// knows. A test calls it on the settings Load answered, since it cannot set a provider's
// configuration itself. It reaches no issuer the boot reads through its KeysFunc, which a test
// arms itself.
func (s Settings) WithWaitArm(arm oidc.WaitArm) Settings {
	s.arm = arm
	return s
}

// ConfigOf is kind's own parsed configuration, as every question of that provider reads it
// (configOf: the shared fields and the wait arm merged in), and false for a kind this build does
// not hold or one whose settings were never loaded.
func ConfigOf[T any](s Settings, kind identity.Kind) (T, bool) {
	if _, held := s.configs[kind]; !held {
		var zero T
		return zero, false
	}
	typed, ok := s.configOf(kind).(T)
	return typed, ok
}

// configOf is kind's parsed configuration, carrying the fields config hands every provider
// (WithShared) and, for a provider that reads its issuers itself, the wait arm (WithWaitArm), and
// the provider's own zero value for a Settings that was never loaded: a zero Settings is a broker
// told nothing, which every provider reads as trusting no issuer and listing nothing, rather than
// a nil no question of a provider's could be asked of.
func (s Settings) configOf(kind identity.Kind) identity.ProviderConfig {
	for _, e := range entries {
		if e.kind != kind {
			continue
		}
		cfg, held := s.configs[kind]
		if !held {
			cfg = e.zero()
		}
		if shares, ok := cfg.(identity.SharingConfig); ok {
			cfg = shares.WithShared(s.shared)
		}
		if armed, ok := cfg.(identity.ArmedConfig); ok {
			cfg = armed.WithWaitArm(s.arm)
		}
		return cfg
	}
	return nil
}

// Serves answers nil when a provider of kind verifies a caller of use, and that provider's own
// sentence, naming the variable its tokens need, when it does not. A kind no provider of this
// build holds is refused naming the setting and the kind: such a caller could never authenticate,
// and a start that took it would refuse every one of its calls with nothing naming the cause (a
// build that left the provider out with -tags cipher_no_<kind>).
func (s Settings) Serves(kind identity.Kind, use identity.Use, site identity.Site) error {
	for _, e := range entries {
		if e.kind != kind {
			continue
		}
		// Only an account a provider reads names a kind here, and register holds every provider
		// that reads accounts to answer Serves.
		return s.configOf(kind).(identity.ServingConfig).Serves(use, site)
	}
	return fmt.Errorf("%s names a %s account, and this build of cipherd holds no %s identity provider", site.Setting, kind, kind)
}

// EntryIssuers is the answer of account's own provider to which of its issuers the account of
// setting's entry text is taken from (identity.IssuerNamingConfig): names is the entry's field
// after its account, "" where it gives none, and the refusal of names that provider's issuers
// cannot answer is its own. Every setting the broker owns that names a caller's account reads its
// entries' issuer names here, so no setting declares a provider's kind. A kind no provider of this
// build holds is refused as Serves refuses it.
func (s Settings) EntryIssuers(account identity.Account, setting, text, names string) ([]string, error) {
	for _, e := range entries {
		if e.kind != account.Kind {
			continue
		}
		// Only an account a provider reads names a kind here, and register holds every provider
		// that reads accounts to answer EntryIssuers.
		return s.configOf(e.kind).(identity.IssuerNamingConfig).EntryIssuers(setting, text, names)
	}
	return nil, fmt.Errorf("%s names a %s account, and this build of cipherd holds no %s identity provider", setting, account.Kind, account.Kind)
}

// PodsServed answers nil when the pod provider trusts a cluster, and its sentence, naming setting
// and the variables a pod's token needs, when it does not. A build with no pod provider refuses
// every setting about pods.
func (s Settings) PodsServed(setting string) error {
	for _, e := range entries {
		if pods, ok := s.configOf(e.kind).(identity.PodsServingConfig); ok {
			return pods.PodsServed(setting)
		}
	}
	return fmt.Errorf("%s names a pod's account, and this build of cipherd holds no identity provider that verifies a pod's token", setting)
}

// PodAudiences is every audience the pod provider takes a pod's token for
// (identity.PodAudiencesConfig), nil in a build with no pod provider.
func (s Settings) PodAudiences() []string {
	for _, e := range entries {
		if pods, ok := s.configOf(e.kind).(identity.PodAudiencesConfig); ok {
			return pods.PodAudiences()
		}
	}
	return nil
}

// PodEntryIssuers is EntryIssuers for the pod provider's accounts: the issuers of names, a
// setting's field naming the issuers a pod's token may come from. A build with no pod provider
// refuses it.
func (s Settings) PodEntryIssuers(setting, text, names string) ([]string, error) {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return s.EntryIssuers(identity.Account{Kind: e.kind}, setting, text, names)
		}
	}
	return nil, fmt.Errorf("%s names a pod's issuer, and this build of cipherd holds no identity provider that verifies a pod's token", setting)
}

// Check is each provider's own rule against what config owns, in rank order. A provider reads
// what config owns from its own configuration (WithShared), so this passes nothing.
func (s Settings) Check() error {
	for _, e := range entries {
		checks, ok := s.configOf(e.kind).(identity.CheckingConfig)
		if !ok {
			continue
		}
		if err := checks.Check(); err != nil {
			return err
		}
	}
	return nil
}

// NATSAudience is whether any provider's own NATS audience setting carries a value
// (BROKER_NATS_K8S_AUDIENCE, BROKER_NATS_GOOGLE_AUDIENCE). The broker asks it where it decides
// whether a BROKER_NATS_* setting is set at all (config's loadNATSCallout), so each of those
// variables has one owner: the provider whose tokens it names.
func (s Settings) NATSAudience() bool {
	for _, e := range entries {
		if nats, ok := s.configOf(e.kind).(identity.NATSAudienceConfig); ok && nats.NATSAudienceSet() {
			return true
		}
	}
	return false
}

// ResultWorkflows is whether any provider lists callers whose tokens write only the results of
// their project's spec checks (the github provider's BROKER_EXCHANGE_RESULT_WORKFLOWS). The
// broker asks it where it holds the airlock's profiles to what those runs need
// (config.ResultsEntryRules), which reads a file no provider sees; a build without that provider
// answers false.
func (s Settings) ResultWorkflows() bool {
	for _, e := range entries {
		if results, ok := s.configOf(e.kind).(identity.ResultWorkflowsConfig); ok && results.ResultWorkflows() {
			return true
		}
	}
	return false
}

// Mentions is every place a provider's settings name account, in rank order.
func (s Settings) Mentions(account identity.Account) []identity.Mention {
	var mentions []identity.Mention
	for _, e := range entries {
		if mentions_, ok := s.configOf(e.kind).(identity.MentioningConfig); ok {
			mentions = append(mentions, mentions_.Mentions(account)...)
		}
	}
	return mentions
}

// Services is every service the providers' entries name, sorted and each once: the owners a
// secret may name beside BROKER_SERVICES'.
func (s Settings) Services() []string {
	var services []string
	for _, e := range entries {
		if registers, ok := s.configOf(e.kind).(identity.ServicingConfig); ok {
			services = append(services, registers.Services()...)
		}
	}
	slices.Sort(services)
	return slices.Compact(services)
}

// Reservations is the fixed-name list the configured providers' exchange listings compose,
// without opening an issuer or reading a key set. Every configuration lists its exchange
// identities (identity.ProviderConfig.ExchangeListings), and each provider's own constructor
// stays the source of those listings, exactly as at Open. The settings loader asks only for a
// declared handover, so an unset setting adds no work and changes no refusal of an otherwise
// unchanged boot.
func (s Settings) Reservations() ([]exchange.Reservation, error) {
	var listings []exchange.Listing
	for _, e := range entriesByListing() {
		listed, err := s.configOf(e.kind).ExchangeListings()
		if err != nil {
			return nil, err
		}
		listings = append(listings, listed...)
	}
	policy, err := exchange.NewSet(listings)
	if err != nil {
		return nil, err
	}
	return policy.Reservations(), nil
}

// ErrAccountForm is the sentinel every refusal of an account written in no registered provider's
// form wraps, which each setting matches to refuse in its own words (errors.Is).
var ErrAccountForm = identity.ErrAccountForm

// AccountFormError is that refusal, listing the forms of this build's providers, in rank order.
// It is a function rather than a variable because each provider registers in its own init, which
// runs after a package-level variable is set.
func AccountFormError() error {
	// The words an operator greps for, with this build's forms in them; errors.Is classifies the
	// refusal through identity.FormError, which carries the sentinel without printing it.
	return &identity.FormError{Words: "config: an account is " + accountForms()}
}

// AccountForms is every registered provider's account form, in rank order: how a setting names
// an account of each kind this build reads.
func AccountForms() []string {
	var forms []string
	for _, e := range entries {
		if e.accountForm != "" {
			forms = append(forms, e.accountForm)
		}
	}
	return forms
}

// PodAccountForm is how a setting names a pod's account, the pod provider's own form, and "" in
// a build that holds no pod provider.
func PodAccountForm() string {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return e.accountForm
		}
	}
	return ""
}

// IsPodKind reports whether kind is the pod provider's, the kind a pod's account carries. In a
// build that holds no pod provider it is false for every kind, the empty kind among them. A
// setting or a decision that admits only a pod's account asks it, so it names no provider.
func IsPodKind(kind identity.Kind) bool {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return e.kind == kind
		}
	}
	return false
}

// accountForms is every registered provider's account form, in rank order, joined as a sentence
// lists them: "A or B", "A, B or C".
func accountForms() string {
	var forms []string
	for _, e := range entries {
		if e.accountForm != "" {
			forms = append(forms, e.accountForm)
		}
	}
	switch len(forms) {
	case 0:
		return "of no form this build of cipherd reads: it holds no identity provider that names one"
	case 1:
		return forms[0]
	}
	return strings.Join(forms[:len(forms)-1], ", ") + " or " + forms[len(forms)-1]
}

// ParseAccount reads account as the broker's settings write one, asking each provider in rank
// order: the first that claims the text answers it, with its own refusal for an account of its
// form that it does not take. An account no provider claims is ErrAccountForm. Every setting that
// names a caller's account reads it here, so no setting admits an account another refuses.
func ParseAccount(setting, text, account string) (identity.Account, error) {
	for _, e := range entries {
		if e.parseAccount == nil {
			continue
		}
		parsed, claimed, err := e.parseAccount(setting, text, account)
		if claimed {
			return parsed, err
		}
	}
	return identity.Account{}, AccountFormError()
}

// ParsePodAccount reads account as a pod's, for the settings that name one outside a provider
// package (BROKER_SERVICES, BROKER_SERVICE_LOGINS, BROKER_POD_OPERATORS,
// BROKER_SESSION_ACCOUNT_PAIRS, BROKER_POD_REGISTRARS): the pod provider's own reading, refused
// in its words.
func ParseServiceAccount(setting, text, account string) (string, error) {
	for _, e := range entries {
		if e.parseServiceAccount != nil {
			return e.parseServiceAccount(setting, text, account)
		}
	}
	return "", fmt.Errorf("%s names the account a service runs as, and this build of cipherd holds no identity provider that reads one", setting)
}

// ParsePodAccount reads account as a pod's, for the settings whose refusal of a namespace's
// default account says the broker cannot tell which pod is asking (BROKER_POD_OPERATORS,
// BROKER_SESSION_ACCOUNT_PAIRS).
func ParsePodAccount(setting, text, account string) (string, error) {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return e.parsePodAccount(setting, text, account)
		}
	}
	return "", fmt.Errorf("%s names a pod's account, and this build of cipherd holds no identity provider that reads one", setting)
}

// ParsePodPrincipal reads a principal as a pod's account, for settings that name the principal
// the token exchange claims a session name for. The spelling and refusal are the provider's own.
func ParsePodPrincipal(setting, text, principal string) (string, error) {
	for _, e := range entries {
		if e.parsePodPrincipal != nil {
			return e.parsePodPrincipal(setting, text, principal)
		}
	}
	return "", fmt.Errorf("%s names a pod's account, and this build of cipherd holds no identity provider that reads one", setting)
}

// Open builds every provider of this build from its own settings, in listingRank order, reading
// each issuer's keys once through keysFor, but for the issuers a provider reads itself in the
// background until ctx ends, and the registry of them with the caller verifiers each use is
// authenticated with. A provider refuses an entry it cannot serve as it is built, so two entries
// of different providers that fix one session name are refused for the one built first
// (TestTwoProvidersEntriesAreRefusedForTheWorkflowFirst).
func Open(ctx context.Context, s Settings, keysFor KeysFunc) (Boot, error) {
	read := map[string]*oidc.Keys{}
	keys := func(issuer string) (*oidc.Keys, error) {
		if k, ok := read[issuer]; ok {
			return k, nil
		}
		k, err := keysFor(ctx, issuer)
		if err != nil {
			return nil, err
		}
		read[issuer] = k
		return k, nil
	}
	var b Boot
	providers := make([]identity.Provider, 0, len(entries))
	callers := map[identity.Use][]identity.CallerVerifier{}
	settings := map[string]string{}
	for _, e := range entriesByListing() {
		opened, err := s.configOf(e.kind).Open(ctx, keys)
		if err != nil {
			return Boot{}, err
		}
		providers = append(providers, opened.Provider)
		for _, use := range []identity.Use{identity.UseAPI, identity.UseNATS} {
			if verifier, ok := opened.Callers[use]; ok {
				callers[use] = append(callers[use], verifier)
			}
		}
		if opened.Pods != nil {
			b.Pods = opened.Pods
		}
		if opened.PodRegistration != nil {
			b.PodRegistration = opened.PodRegistration
		}
		if opened.Issuers != nil {
			b.Issuers = opened.Issuers
		}
		if err := settingsfields.Merge(settings, opened.Settings); err != nil {
			return Boot{}, fmt.Errorf("identity: the %s provider's settings fields: %w", e.kind, err)
		}
	}
	registry, err := identity.NewRegistry(providers, callers)
	if err != nil {
		return Boot{}, err
	}
	// Every listed service of the NATS auth service needs its own kind's NATS audience: without
	// it the auth service could not verify that service's token, so a broker that would refuse
	// every one of its connections refuses to start instead. It is checked here, where the
	// verifiers are built, rather than where the settings are read, because a broker that runs
	// no auth service lists no service here and holds none of them to an audience.
	for _, service := range s.shared.NATSServices {
		if !slices.ContainsFunc(callers[identity.UseNATS], func(v identity.CallerVerifier) bool { return v.Kind() == service.Kind }) {
			if err := s.Serves(service.Kind, identity.UseNATS, identity.Site{Setting: "BROKER_NATS_SERVICES", Entry: service.Name}); err != nil {
				return Boot{}, err
			}
		}
	}
	b.Registry = registry
	b.SettingsFields = settings
	s.logExchange()
	return b, nil
}

// logExchange says once at boot which subject token issuers the exchange accepts, rather than
// leaving an operator to read it out of a refusal: one line from each provider that accepts one,
// and one line saying so when none does.
func (s Settings) logExchange() {
	var logged bool
	for _, e := range entries {
		if logs, ok := s.configOf(e.kind).(identity.LoggingConfig); ok {
			logs.LogSettings()
		}
	}
	for _, e := range entries {
		if s.configOf(e.kind).Exchanges() {
			logged = true
		}
	}
	if !logged {
		slog.Info("token exchange", "state", "unconfigured", "detail", "no subject token issuer is set, so no pod, workflow run or machine exchanges")
		return
	}
	fields := []any{"state", "on"}
	for _, e := range entries {
		fields = append(fields, s.configOf(e.kind).ExchangeFields()...)
	}
	slog.Info("token exchange", fields...)
}

// Bindings is one provider's own parse of its service bindings. Only the service names it
// registers are policy input; the accounts it binds them to stay the provider's.
type Bindings interface {
	Services() []string
}

// ServiceBindings is every provider's service bindings parsed (LoadServiceBindings), which
// config's policy parse reads the registered services from and config.Load hands the full load
// (LoadWithServiceBindings). Its zero value holds none, so each provider parses its own.
type ServiceBindings struct {
	byKind map[identity.Kind]Bindings
}

// ServiceBindingSettings are the settings LoadServiceBindings reads in this build, sorted and each
// once: no issuer, audience, exchange or credential setting.
func ServiceBindingSettings() []string {
	settings := []string{}
	for _, e := range entries {
		settings = append(settings, e.bindingSettings...)
	}
	slices.Sort(settings)
	return slices.Compact(settings)
}

// LoadServiceBindings parses each provider's service bindings alone (ServiceBindingSettings),
// each refused in its provider's words. It loads no provider, requires no audience and reads no
// file or credential: the audience-dependent refusals stay the full load's, which
// LoadWithServiceBindings runs on this parse.
func LoadServiceBindings(getenv func(string) string) (ServiceBindings, error) {
	bindings := ServiceBindings{byKind: map[identity.Kind]Bindings{}}
	for _, e := range entries {
		if e.parseBindings == nil {
			continue
		}
		parsed, err := e.parseBindings(getenv)
		if err != nil {
			return ServiceBindings{}, err
		}
		bindings.byKind[e.kind] = parsed
	}
	return bindings, nil
}

// Services is the services every provider's bindings register, sorted and each once.
func (b ServiceBindings) Services() []string {
	services := []string{}
	for _, bindings := range b.byKind {
		services = append(services, bindings.Services()...)
	}
	slices.Sort(services)
	return slices.Compact(services)
}

// MachineService recognizes a stored machine subject without opening an identity provider.
func (b ServiceBindings) MachineService(subject string) string {
	for _, bindings := range b.byKind {
		reader, ok := bindings.(interface{ MachineService(string) string })
		if ok {
			if service := reader.MachineService(subject); service != "" {
				return service
			}
		}
	}
	return ""
}
