package boot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/oidc"
)

type KeysFunc func(ctx context.Context, issuer string) (*oidc.Keys, error)

// KeysOf reads an issuer's keys from where its discovery document names them. arm is the limit of each wait, and nil is oidc's own.
func KeysOf(arm oidc.WaitArm) KeysFunc {
	return func(ctx context.Context, issuer string) (*oidc.Keys, error) {
		discovery, cancel := context.WithTimeout(ctx, oidc.DiscoveryTimeout)
		defer cancel()
		return oidc.NewKeys(discovery, issuer, oidc.WithWaitArm(arm))
	}
}

type Boot struct {
	Registry        *identity.Registry
	Pods            identity.PodVerifier
	PodRegistration identity.PodVerifier
	Issuers         []oidc.NamedIssuer
	SettingsFields  map[string]string
}

type Settings struct {
	configs map[identity.Kind]identity.ProviderConfig
	shared  identity.Shared
	arm     oidc.WaitArm
}

type entry struct {
	kind                identity.Kind
	rank                int
	listingRank         int
	zero                func() identity.ProviderConfig
	load                func(getenv func(string) string) (identity.ProviderConfig, error)
	parseAccount        func(setting, text, account string) (identity.Account, bool, error)
	parsePodAccount     func(setting, text, account string) (string, error)
	parsePodPrincipal   func(setting, text, principal string) (string, error)
	parseServiceAccount func(setting, text, account string) (string, error)
	accountForm         string
	holdReader          bool
	taskRole            bool
	bindingSettings     []string
	parseBindings       func(getenv func(string) string) (Bindings, error)
	loadWithBindings    func(getenv func(string) string, bindings Bindings) (identity.ProviderConfig, error)
	// parseRegisteredAccount reads the pod side of a BROKER_POD_REGISTRARS pair that names an
	// account of this provider's own form, claimed false for one it does not
	// (Settings.ParseRegisteredPodAccount).
	parseRegisteredAccount func(cfg identity.ProviderConfig, setting, text, account string) (string, bool, error)
}

var entries []entry

// register adds a provider's entry; each per-kind file calls it once from its init.
func register(e entry) {
	if _, serves := e.zero().(identity.ServingConfig); e.parseAccount != nil && !serves {
		panic("identity/boot: the " + string(e.kind) + " provider reads accounts and its configuration answers no Serves (identity.ServingConfig)")
	}
	if _, names := e.zero().(identity.IssuerNamingConfig); e.parseAccount != nil && !names {
		panic("identity/boot: the " + string(e.kind) + " provider reads accounts and its configuration answers no EntryIssuers (identity.IssuerNamingConfig)")
	}
	if _, servicing := e.zero().(identity.ServicingConfig); servicing && (e.parseBindings == nil || e.loadWithBindings == nil || len(e.bindingSettings) == 0) {
		panic("identity/boot: the " + string(e.kind) + " provider registers services (identity.ServicingConfig) and gives no service bindings (bindingSettings, parseBindings, loadWithBindings)")
	}
	entries = append(entries, e)
	slices.SortStableFunc(entries, func(a, b entry) int { return a.rank - b.rank })
}

func entriesByListing() []entry {
	byListing := append([]entry(nil), entries...)
	slices.SortStableFunc(byListing, func(a, b entry) int { return a.listingRank - b.listingRank })
	return byListing
}

func Kinds() []identity.Kind {
	kinds := make([]identity.Kind, len(entries))
	for i, e := range entries {
		kinds[i] = e.kind
	}
	return kinds
}

func Load(getenv func(string) string) (Settings, error) {
	return LoadWithServiceBindings(getenv, ServiceBindings{})
}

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

func (s Settings) WithShared(shared identity.Shared) Settings {
	s.shared = shared
	return s
}

func (s Settings) WithPersonPods(persons identity.PersonPods) Settings {
	s.shared.PersonPods = persons
	return s
}

func (s Settings) WithWaitArm(arm oidc.WaitArm) Settings {
	s.arm = arm
	return s
}

func ConfigOf[T any](s Settings, kind identity.Kind) (T, bool) {
	if _, held := s.configs[kind]; !held {
		var zero T
		return zero, false
	}
	typed, ok := s.configOf(kind).(T)
	return typed, ok
}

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

func (s Settings) Serves(kind identity.Kind, use identity.Use, site identity.Site) error {
	for _, e := range entries {
		if e.kind != kind {
			continue
		}
		return s.configOf(kind).(identity.ServingConfig).Serves(use, site)
	}
	return fmt.Errorf("%s names a %s account, and this build of cipherd holds no %s identity provider", site.Setting, kind, kind)
}

func (s Settings) EntryIssuers(account identity.Account, setting, text, names string) ([]string, error) {
	for _, e := range entries {
		if e.kind != account.Kind {
			continue
		}
		return s.configOf(e.kind).(identity.IssuerNamingConfig).EntryIssuers(setting, text, names)
	}
	return nil, fmt.Errorf("%s names a %s account, and this build of cipherd holds no %s identity provider", setting, account.Kind, account.Kind)
}

func (s Settings) PodsServed(setting string) error {
	for _, e := range entries {
		if pods, ok := s.configOf(e.kind).(identity.PodsServingConfig); ok {
			return pods.PodsServed(setting)
		}
	}
	return fmt.Errorf("%s names a pod's account, and this build of cipherd holds no identity provider that verifies a pod's token", setting)
}

func (s Settings) PodAudiences() []string {
	for _, e := range entries {
		if pods, ok := s.configOf(e.kind).(identity.PodAudiencesConfig); ok {
			return pods.PodAudiences()
		}
	}
	return nil
}

func (s Settings) PodEntryIssuers(setting, text, names string) ([]string, error) {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return s.EntryIssuers(identity.Account{Kind: e.kind}, setting, text, names)
		}
	}
	return nil, fmt.Errorf("%s names a pod's issuer, and this build of cipherd holds no identity provider that verifies a pod's token", setting)
}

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

func (s Settings) NATSAudience() bool {
	for _, e := range entries {
		if nats, ok := s.configOf(e.kind).(identity.NATSAudienceConfig); ok && nats.NATSAudienceSet() {
			return true
		}
	}
	return false
}

func (s Settings) ResultWorkflows() bool {
	for _, e := range entries {
		if results, ok := s.configOf(e.kind).(identity.ResultWorkflowsConfig); ok && results.ResultWorkflows() {
			return true
		}
	}
	return false
}

func (s Settings) Mentions(account identity.Account) []identity.Mention {
	var mentions []identity.Mention
	for _, e := range entries {
		if mentions_, ok := s.configOf(e.kind).(identity.MentioningConfig); ok {
			mentions = append(mentions, mentions_.Mentions(account)...)
		}
	}
	return mentions
}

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

// SingleIssuerPodAccounts lists the pod accounts whose exchange entries take one issuer.
func (s Settings) SingleIssuerPodAccounts() (map[string]bool, error) {
	for _, e := range entries {
		if e.parsePodPrincipal == nil {
			continue
		}
		listings, err := s.configOf(e.kind).ExchangeListings()
		if err != nil {
			return nil, err
		}
		accounts := make(map[string]bool, len(listings))
		for _, listing := range listings {
			account, err := e.parsePodPrincipal("pod exchange entry", listing.Principal, listing.Principal)
			if err != nil {
				return nil, err
			}
			accounts[account] = len(listing.Issuers) == 1
		}
		return accounts, nil
	}
	return nil, nil
}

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

var ErrAccountForm = identity.ErrAccountForm

func AccountFormError() error { return formError(AccountForms()) }

func formError(forms []string) error {
	return &identity.FormError{Words: "config: an account is " + inWords(forms)}
}

// AccountForms is how any setting writes an account.
func AccountForms() []string { return formsOf(func(e entry) bool { return !e.taskRole }) }

// NATSAccountForms is how BROKER_NATS_SERVICES writes an account. The roles of a service's tasks sign in
// to the hub alone, so no other setting takes their form.
func NATSAccountForms() []string { return formsOf(func(entry) bool { return true }) }

func formsOf(taken func(entry) bool) []string {
	var forms []string
	for _, e := range entries {
		if e.accountForm != "" && taken(e) {
			forms = append(forms, e.accountForm)
		}
	}
	return forms
}

func PodAccountForm() string {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return e.accountForm
		}
	}
	return ""
}

func IsPodKind(kind identity.Kind) bool {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return e.kind == kind
		}
	}
	return false
}

// IsTaskRoleKind says whether an account of kind can be the role of one service's tasks, which nothing
// else can take on. The broker sees the role's name alone, so the operator sees to the rest.
func IsTaskRoleKind(kind identity.Kind) bool {
	return slices.ContainsFunc(entries, func(e entry) bool { return e.kind == kind && e.taskRole })
}

func IsHoldReaderKind(kind identity.Kind) bool {
	for _, e := range entries {
		if e.kind == kind {
			return e.holdReader
		}
	}
	return false
}

func inWords(forms []string) string {
	switch len(forms) {
	case 0:
		return "of no form this build of cipherd reads: it holds no identity provider that names one"
	case 1:
		return forms[0]
	}
	return strings.Join(forms[:len(forms)-1], ", ") + " or " + forms[len(forms)-1]
}

// ParseAccount reads an account that any setting takes, in a form of AccountForms.
func ParseAccount(setting, text, account string) (identity.Account, error) {
	for _, e := range entries {
		if e.parseAccount == nil || e.taskRole {
			continue
		}
		if parsed, claimed, err := e.parseAccount(setting, text, account); claimed {
			return parsed, err
		}
	}
	return identity.Account{}, AccountFormError()
}

// ParseNATSAccount reads an account that signs in to the hub: one that ParseAccount reads, or the role of a
// service's tasks where the broker has the settings to verify its token.
func (s Settings) ParseNATSAccount(setting, text, account string) (identity.Account, error) {
	for _, e := range entries {
		if e.parseAccount == nil || !e.taskRole {
			continue
		}
		parsed, claimed, err := e.parseAccount(setting, text, account)
		if !claimed {
			continue
		}
		if err == nil {
			err = s.Serves(e.kind, identity.UseNATS, identity.Site{Setting: setting, Entry: text})
		}
		return parsed, err
	}
	parsed, err := ParseAccount(setting, text, account)
	if errors.Is(err, ErrAccountForm) {
		return identity.Account{}, formError(NATSAccountForms())
	}
	return parsed, err
}

func ParseServiceAccount(setting, text, account string) (string, error) {
	for _, e := range entries {
		if e.parseServiceAccount != nil {
			return e.parseServiceAccount(setting, text, account)
		}
	}
	return "", fmt.Errorf("%s names the account a service runs as, and this build of cipherd holds no identity provider that reads one", setting)
}

func ParsePodAccount(setting, text, account string) (string, error) {
	for _, e := range entries {
		if e.parsePodAccount != nil {
			return e.parsePodAccount(setting, text, account)
		}
	}
	return "", fmt.Errorf("%s names a pod's account, and this build of cipherd holds no identity provider that reads one", setting)
}

func ParsePodPrincipal(setting, text, principal string) (string, error) {
	for _, e := range entries {
		if e.parsePodPrincipal != nil {
			return e.parsePodPrincipal(setting, text, principal)
		}
	}
	return "", fmt.Errorf("%s names a pod's account, and this build of cipherd holds no identity provider that reads one", setting)
}

// ParseRegisteredPodAccount reads account, the pod side of a BROKER_POD_REGISTRARS pair, where a
// provider whose workloads are instances an issuer names claims its form
// (entry.parseRegisteredAccount, read against that provider's configuration), in that provider's
// words. claimed is false for an account no such provider claims, which the caller reads as a
// pod's account.
func (s Settings) ParseRegisteredPodAccount(setting, text, account string) (parsed string, claimed bool, err error) {
	for _, e := range entries {
		if e.parseRegisteredAccount == nil {
			continue
		}
		if parsed, claimed, err := e.parseRegisteredAccount(s.configOf(e.kind), setting, text, account); claimed {
			return parsed, true, err
		}
	}
	return "", false, nil
}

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

type Bindings interface {
	Services() []string
}

type ServiceBindings struct {
	byKind map[identity.Kind]Bindings
}

func ServiceBindingSettings() []string {
	settings := []string{}
	for _, e := range entries {
		settings = append(settings, e.bindingSettings...)
	}
	slices.Sort(settings)
	return slices.Compact(settings)
}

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

func (b ServiceBindings) Services() []string {
	services := []string{}
	for _, bindings := range b.byKind {
		services = append(services, bindings.Services()...)
	}
	slices.Sort(services)
	return slices.Compact(services)
}
