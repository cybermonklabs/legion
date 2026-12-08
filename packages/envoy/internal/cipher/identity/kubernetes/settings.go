package kubernetes

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The broker's questions this configuration answers (identity.ProviderConfig and the optional
// interfaces beside it).
var (
	_ identity.ProviderConfig     = Config{}
	_ identity.ListingConfig      = Config{}
	_ identity.ServingConfig      = Config{}
	_ identity.PodsServingConfig  = Config{}
	_ identity.MentioningConfig   = Config{}
	_ identity.NATSAudienceConfig = Config{}
)

// AccountForm is how a Kubernetes account is written wherever the broker's settings name one.
const AccountForm = "system:serviceaccount:<namespace>:<name>"

// defaultServiceAccount is the account name Kubernetes gives every namespace and runs every pod
// whose spec names no account as.
const defaultServiceAccount = "default"

// LoadConfig reads this provider's own variables from getenv, in the order config.Load read them:
// BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE (each needing the other),
// BROKER_EXCHANGE_K8S_AUDIENCE, BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS,
// BROKER_EXCHANGE_JOB_ACCOUNTS, BROKER_NATS_K8S_AUDIENCE and BROKER_POD_REGISTRATION_AUDIENCE.
// The job entries join Accounts after BROKER_EXCHANGE_ACCOUNTS' own, so New numbers a job entry
// after every other account entry. Every refusal is the one config.Load answered, word for word.
func LoadConfig(getenv func(string) string) (Config, error) {
	issuer, audience, err := oidc.ConfigFromEnv(getenv, "BROKER_K8S_OIDC_ISSUER", "BROKER_K8S_OIDC_AUDIENCE")
	if err != nil {
		return Config{}, err
	}
	audiences, err := parseAudienceList("BROKER_K8S_OIDC_AUDIENCE", audience)
	if err != nil {
		return Config{}, err
	}
	c := Config{
		Issuer:           issuer,
		Audiences:        audiences,
		ExchangeAudience: strings.TrimSpace(getenv("BROKER_EXCHANGE_K8S_AUDIENCE")),
		NATSAudience:     strings.TrimSpace(getenv("BROKER_NATS_K8S_AUDIENCE")),
	}
	if c.ExchangeAudience != "" && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_K8S_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, the cluster whose pods carry it")
	}
	if c.Accounts, err = parseAccounts("BROKER_EXCHANGE_ACCOUNTS", getenv("BROKER_EXCHANGE_ACCOUNTS")); err != nil {
		return Config{}, err
	}
	if len(c.Accounts) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	if c.Reads, err = parseReadAccounts("BROKER_EXCHANGE_READ_ACCOUNTS", getenv("BROKER_EXCHANGE_READ_ACCOUNTS")); err != nil {
		return Config{}, err
	}
	if len(c.Reads) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_READ_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	// BROKER_EXCHANGE_JOB_ACCOUNTS: the Kubernetes service accounts whose pods run a job that writes
	// for no person, whitespace-separated <service account>=<projects>[=<session>] entries, such as
	// system:serviceaccount:example-ns:example-job=EXAMPLE or
	// system:serviceaccount:example-ns:example-sweeper=public,PRIVA,PRIVB=example-sweeper. The
	// projects are one project key, or public followed by ,<key> for each of at most 16 private
	// projects, the keys in any order, public counting toward none (exchange.ParseJobProjects). The
	// token minted for a pod of the account names the account as its service and no person, holds no
	// OAuth scope, so a route that needs one refuses it before Dispatch's project check runs, and
	// carries the entry's projects whatever the exchange request names: the project scope named and
	// its one project, for which that check judges the token as it judges a person's named token for
	// that project, or the project scope public and the private projects, beside which it reaches
	// every public project. At this release Dispatch does not read a public token's list, so such a
	// token writes wherever a token that names no project may. A request may name no project or only
	// projects of the entry, and one naming any other is refused. It writes under the session the
	// entry fixes; an entry that fixes none requires the pod to name its own session, which a
	// registration (BROKER_POD_REGISTRARS) may choose for it. The session is everything after the
	// second "=", so it alone may carry one. Refused at start, naming the setting and the entry: an
	// entry not of that form or with a blank account; an account that is not
	// system:serviceaccount:<namespace>:<name>, or is a namespace's default account; an account listed
	// twice; projects of any other spelling; an account BROKER_EXCHANGE_ACCOUNTS or
	// BROKER_EXCHANGE_READ_ACCOUNTS lists too, since one account has one answer; and an account
	// BROKER_POD_OPERATORS maps to a person. Needs BROKER_K8S_OIDC_ISSUER and
	// BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present. A broker of a build older than this
	// setting does not read it, so it mints those accounts no token at all. Unset, no account
	// exchanges for a job's token.
	jobs, err := parseJobAccounts("BROKER_EXCHANGE_JOB_ACCOUNTS", getenv("BROKER_EXCHANGE_JOB_ACCOUNTS"))
	if err != nil {
		return Config{}, err
	}
	if len(jobs) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_JOB_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	if err := listingRefusal(c.Accounts, c.Reads, jobs); err != nil {
		return Config{}, err
	}
	c.Accounts = append(c.Accounts, jobs...)
	if c.NATSAudience != "" && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_NATS_K8S_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, whose projected tokens a service presents to the NATS auth service")
	}
	c.PodRegistrationAudience = strings.TrimSpace(getenv("BROKER_POD_REGISTRATION_AUDIENCE"))
	if c.PodRegistrationAudience != "" && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_POD_REGISTRATION_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, the cluster whose pods' tokens carry it")
	}
	if err := c.issuerAudience(); err != nil {
		return Config{}, err
	}
	if err := c.audienceClash(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// issuerAudience refuses an audience of this cluster's tokens that is the issuer itself. It
// compares each audience BROKER_K8S_OIDC_AUDIENCE lists, BROKER_EXCHANGE_K8S_AUDIENCE,
// BROKER_NATS_K8S_AUDIENCE and BROKER_POD_REGISTRATION_AUDIENCE, each where it is set, with
// BROKER_K8S_OIDC_ISSUER, any trailing / removed from both, since a trailing / names the same
// issuer URL, and refuses the first equal one, naming the setting and BROKER_K8S_OIDC_ISSUER and
// never a token. The Kubernetes API server takes a ServiceAccount token whose audience is its
// issuer (its --api-audiences defaults to its --service-account-issuer), so each token of that
// audience a pod sends the broker or the hub would be a Kubernetes API token of its account too.
// LoadConfig asks it before audienceClash, so a configuration that also names one audience in two
// settings is refused for the issuer, the mistake that reaches beyond the broker.
func (c Config) issuerAudience() error {
	issuer := strings.TrimRight(c.Issuer, "/")
	isIssuer := func(audience string) bool { return audience != "" && strings.TrimRight(audience, "/") == issuer }
	refusal := func(setting string) error {
		return fmt.Errorf("%s the issuer BROKER_K8S_OIDC_ISSUER names, a trailing / aside: the Kubernetes API server takes a ServiceAccount token whose audience is its issuer, so a token of it would be a Kubernetes API token of its account too; give the setting an audience of its own", setting)
	}
	for _, listed := range c.Audiences {
		if isIssuer(listed) {
			return refusal("BROKER_K8S_OIDC_AUDIENCE lists")
		}
	}
	for _, single := range []struct{ setting, audience string }{
		{"BROKER_EXCHANGE_K8S_AUDIENCE", c.ExchangeAudience},
		{"BROKER_NATS_K8S_AUDIENCE", c.NATSAudience},
		{"BROKER_POD_REGISTRATION_AUDIENCE", c.PodRegistrationAudience},
	} {
		if isIssuer(single.audience) {
			return refusal(single.setting + " is")
		}
	}
	return nil
}

// audienceClash refuses an audience of this cluster's tokens that two settings name, naming both:
// an audience BROKER_K8S_OIDC_AUDIENCE lists that BROKER_POD_REGISTRATION_AUDIENCE,
// BROKER_EXCHANGE_K8S_AUDIENCE or BROKER_NATS_K8S_AUDIENCE names too, one audience listed alone
// included, and a registration audience equal to the exchange's or the NATS auth service's, each
// compared where it is set. A listed audience is taken at every route that reads
// BROKER_K8S_OIDC_AUDIENCE, and each other setting's audience at its own routes alone: the
// exchange's at the token exchange, the NATS auth service's at that service and the NATS writer
// hold, and the registration audience at POST /v1/oauth/exchange/pod-sessions. So a token of an
// audience two settings name would be spendable on both settings' routes. A refusal of the
// registration audience quotes it; the others name the settings alone. The order is the one
// config.Load refused in, so a configuration with two clashes is refused for the same one.
func (c Config) audienceClash() error {
	others := []struct{ setting, audience, routes string }{
		{"BROKER_EXCHANGE_K8S_AUDIENCE", c.ExchangeAudience, "the token exchange"},
		{"BROKER_NATS_K8S_AUDIENCE", c.NATSAudience, "the NATS auth service and the NATS writer hold"},
	}
	registrationRefusal := func(other string) error {
		return fmt.Errorf("BROKER_POD_REGISTRATION_AUDIENCE is %q, which %s too: a token of the registration audience is accepted at POST /v1/oauth/exchange/pod-sessions alone, so give it an audience no other setting names", c.PodRegistrationAudience, other)
	}
	for _, listed := range c.Audiences {
		if c.PodRegistrationAudience != "" && listed == c.PodRegistrationAudience {
			return registrationRefusal("BROKER_K8S_OIDC_AUDIENCE lists")
		}
		for _, other := range others {
			if other.audience != "" && listed == other.audience {
				return fmt.Errorf("BROKER_K8S_OIDC_AUDIENCE lists the audience %s names: a token of it would be spendable both where the broker takes a listed audience and at %s, so give %s an audience BROKER_K8S_OIDC_AUDIENCE does not list", other.setting, other.routes, other.setting)
			}
		}
	}
	if c.PodRegistrationAudience == "" {
		return nil
	}
	for _, other := range others {
		if c.PodRegistrationAudience == other.audience {
			return registrationRefusal(other.setting + " is")
		}
	}
	return nil
}

// Serves is the sentence a Kubernetes account's site needs when this provider verifies no caller
// of use: an account of this kind could never authenticate without the issuer whose tokens it
// presents, so the start is refused where the broker's settings name one. It answers nil where
// the setting that use needs is set.
func (c Config) Serves(use identity.Use, site identity.Site) error {
	switch {
	case use == identity.UseAPI && c.Issuer == "" && site.Edge:
		return fmt.Errorf("%s entry %q names a Kubernetes service account as an edge listener, which needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens it presents", site.Setting, site.Entry)
	case use == identity.UseAPI && c.Issuer == "":
		return fmt.Errorf("%s names a Kubernetes service account, which needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens its callers present", site.Setting)
	case use == identity.UseNATS && c.NATSAudience == "":
		return fmt.Errorf("%s lists %s, a Kubernetes account, and BROKER_NATS_K8S_AUDIENCE is unset, so its token could not be verified", site.Setting, site.Entry)
	}
	return nil
}

// PodsServed is the sentence a setting about pods needs when this provider trusts no cluster: a
// pod's token could be verified against nothing.
func (c Config) PodsServed(setting string) error {
	if c.Issuer != "" {
		return nil
	}
	// Each setting's own words, which an operator greps for: the registrars' names what its pods'
	// tokens are verified against as well, since it lists both sides.
	if setting == "BROKER_POD_REGISTRARS" {
		return fmt.Errorf("%s needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens its registrars log in with and its pods' tokens are verified against", setting)
	}
	return fmt.Errorf("%s needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens its accounts log in with", setting)
}

// Mentions is every place this provider's settings name account: its exchange entry, with the
// person it gives the account or none, its job entry, with the job list it gives it, and its read
// entry, with its service.
func (c Config) Mentions(account identity.Account) []identity.Mention {
	if account.Kind != Kind {
		return nil
	}
	var mentions []identity.Mention
	for _, entry := range c.Accounts {
		if entry.Account != account.Address {
			continue
		}
		if entry.Job.Listed() {
			mentions = append(mentions, identity.Mention{Variable: "BROKER_EXCHANGE_JOB_ACCOUNTS", Job: entry.Job})
			continue
		}
		mentions = append(mentions, identity.Mention{Variable: "BROKER_EXCHANGE_ACCOUNTS", Person: entry.Person})
	}
	for _, entry := range c.Reads {
		if entry.Account == account.Address {
			mentions = append(mentions, identity.Mention{Variable: "BROKER_EXCHANGE_READ_ACCOUNTS", Service: entry.Service, ReadOnly: true})
		}
	}
	return mentions
}

// This provider's entries register no owner of a secret, so it answers no Services: an account
// entry names a person or acts as the account itself, a job entry names the account, and a read
// entry's service is what its minted token calls itself, not an owner a secret may name
// (cmd/cipherd's serviceNames, which registers what the providers answer, and config's
// mappedAccountRefusal, which holds a person's login service apart from it). Only BROKER_SERVICES
// and the google provider's fleets register owners.

// ParseAccount reads account as a Kubernetes service account's subject, answering false for text
// of another form, which another provider may claim. It refuses, naming setting and the entry
// text it came from, a namespace's default account: every pod in that namespace whose spec names
// no account runs as it, so its token proves nothing.
func ParseAccount(setting, text, account string) (identity.Account, bool, error) {
	if !oauthwire.AccountSubject.MatchString(account) {
		return identity.Account{}, false, nil
	}
	if isDefaultServiceAccount(account) {
		return identity.Account{}, true, DefaultAccountRefusal(setting, text)
	}
	return identity.Account{Kind: Kind, Address: account}, true, nil
}

// isDefaultServiceAccount reports whether subject is a namespace's default account, the one
// Kubernetes gives every namespace and runs every pod whose spec names no account as. No setting
// takes one: a token for it says only that some pod of that namespace is asking.
func isDefaultServiceAccount(subject string) bool {
	_, account, _ := strings.Cut(strings.TrimPrefix(subject, "system:serviceaccount:"), ":")
	return account == defaultServiceAccount
}

// DefaultAccountRefusal is the refusal of setting's entry text for naming a namespace's default
// account, whose token any pod of that namespace whose spec names no account can get for the
// broker's audience. Every setting that names a Kubernetes account shares it, so each refuses
// such an account in the same words.
func DefaultAccountRefusal(setting, text string) error {
	return fmt.Errorf("%s names a namespace's default service account, got %q: every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account", setting, text)
}

// podAccountRefusal refuses, naming setting and the entry text, an account no exchange entry for
// a pod, no BROKER_POD_OPERATORS entry and no side of a session account pair may name: one that
// is not AccountForm, and a namespace's default account.
func podAccountRefusal(setting, text, account string) error {
	switch {
	case !oauthwire.AccountSubject.MatchString(account):
		return &identity.FormError{Words: fmt.Sprintf("%s must name %s accounts, got %q", setting, AccountForm, text)}
	case isDefaultServiceAccount(account):
		return fmt.Errorf("%s names a namespace's default service account, got %q: every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account", setting, text)
	}
	return nil
}

// ParseServiceAccount reads account as the account a service runs as, for the settings that name
// one outside this package (BROKER_SERVICES, BROKER_SERVICE_LOGINS, BROKER_POD_REGISTRARS): the
// subject as given, refused for a form that is not AccountForm (identity.FormError, which the
// caller may answer with its own entry grammar) and for a namespace's default account in
// DefaultAccountRefusal's words, which is what those settings have always said — their reader is
// the broker, which gets no pod from such a token at all, where a pod-exchange setting's reader
// cannot tell which pod is asking (podAccountRefusal).
func ParseServiceAccount(setting, text, account string) (string, error) {
	switch {
	case !oauthwire.AccountSubject.MatchString(account):
		return "", &identity.FormError{Words: fmt.Sprintf("%s must name %s accounts, got %q", setting, AccountForm, text)}
	case isDefaultServiceAccount(account):
		return "", DefaultAccountRefusal(setting, text)
	}
	return account, nil
}

// ParsePodAccount reads account as a pod's, for the settings that name one outside this package
// (BROKER_POD_OPERATORS, BROKER_SESSION_ACCOUNT_PAIRS): the subject as given, refused in
// podAccountRefusal's words.
func ParsePodAccount(setting, text, account string) (string, error) {
	if err := podAccountRefusal(setting, text, account); err != nil {
		return "", err
	}
	return account, nil
}

// ParsePodPrincipal reads a pod provider's principal as its account subject, for settings that
// name the principal rather than the account alone. The provider owns both spellings, so a
// setting cannot admit a principal the token exchange would spell differently.
func ParsePodPrincipal(setting, text, principal string) (string, error) {
	account, ok := strings.CutPrefix(principal, Principal(""))
	if !ok {
		return "", fmt.Errorf("%s must name a pod's account as a principal, account:system:serviceaccount:<namespace>:<name>, got %q", setting, text)
	}
	return ParsePodAccount(setting, text, account)
}

// ExchangeListings is this configuration's exchange listing, validated and spelled by the same
// constructor Open uses, without reading issuer keys. The settings loader reads its fixed
// names before opening providers so a declared handover cannot name an entry's fixed session.
func (c Config) ExchangeListings() ([]exchange.Listing, error) {
	provider, err := New(c)
	if err != nil {
		return nil, err
	}
	return provider.Listings(), nil
}

// parseAccounts reads setting's whitespace-separated
// <service account>=<project>=<person>[=<session>] entries, the identities BROKER_EXCHANGE_ACCOUNTS
// lists, in order. The project may be empty (<service account>==<person>), which is the shared
// public-session account's entry: its named tokens act for the person and name no project. The
// person may be empty with it (<service account>==), an account whose tokens act as the
// account itself. It refuses, naming the entry: one not of that form, with a blank account, or
// naming a project and no person, since an entry that names a project names its person, so no
// account entry's token that names a project is personless; an account that is not AccountForm,
// or a namespace's default account (podAccountRefusal); and an account listed twice, since one
// account writes as one identity. New is the second gate, and the session name's own form is its
// to refuse.
func parseAccounts(setting, value string) ([]AccountEntry, error) {
	var entries []AccountEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields, ok := exchange.EntryFields(text, 4)
		if !ok || fields[0] == "" {
			return nil, fmt.Errorf("%s must be <service account>=<project>=<person>[=<session>] entries, the project empty for an entry naming none, the person empty only beside it, and the session everything after the third =, got %q", setting, text)
		}
		if fields[1] != "" && fields[2] == "" {
			return nil, fmt.Errorf("%s names a project and no person in %q; an entry names no person only when it names no project either (<service account>==): an entry that names a project names its person, so no account entry's token that names a project is personless", setting, text)
		}
		if err := podAccountRefusal(setting, text, fields[0]); err != nil {
			return nil, err
		}
		if seen[fields[0]] {
			return nil, fmt.Errorf("%s names the service account %s twice; one account writes as one identity, so name it once", setting, fields[0])
		}
		seen[fields[0]] = true
		entries = append(entries, AccountEntry{Account: fields[0], Project: fields[1], Person: fields[2], Session: fields[3]})
	}
	return entries, nil
}

// parseReadAccounts reads setting's whitespace-separated <service account>=<service>=<session>
// entries, the read entries BROKER_EXCHANGE_READ_ACCOUNTS lists, in order. Every field is
// required and the session is everything after the second "=", so it alone may carry one. It
// refuses, naming the setting and the entry: one with fewer than three fields or a blank one; an
// account that is not AccountForm, or a namespace's default account (podAccountRefusal); a
// service that is not a service's name, or is policy.OwnerShared; and an account listed twice,
// since one account reads as one identity. An account BROKER_EXCHANGE_ACCOUNTS lists too is
// listingRefusal's to refuse, since it reads both settings.
func parseReadAccounts(setting, value string) ([]ReadEntry, error) {
	var entries []ReadEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		// An entry with no session comes back with a blank one (exchange.EntryFields), which the
		// blank check refuses as it refuses any other blank field: a read entry's session is
		// required.
		fields, ok := exchange.EntryFields(text, 3)
		if !ok || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return nil, fmt.Errorf("%s must be <service account>=<service>=<session> entries, every field required and the session everything after the second =, got %q", setting, text)
		}
		account, service, session := fields[0], fields[1], fields[2]
		if err := podAccountRefusal(setting, text, account); err != nil {
			return nil, err
		}
		if !record.ValidService(service) || service == policy.OwnerShared {
			return nil, fmt.Errorf("%s must name services of lowercase letters, digits and hyphens, at most 64, not %s, got %q", setting, policy.OwnerShared, text)
		}
		if seen[account] {
			return nil, fmt.Errorf("%s names the service account %s twice, got %q again; one account reads as one identity, so name it once", setting, account, text)
		}
		seen[account] = true
		entries = append(entries, ReadEntry{Account: account, Service: service, Session: session})
	}
	return entries, nil
}

// parseJobAccounts reads setting's whitespace-separated <service account>=<projects>[=<session>]
// entries, the job accounts BROKER_EXCHANGE_JOB_ACCOUNTS lists, in order, each with its projects
// as Job and no person and no project. It refuses what exchange.ParseJobEntries refuses, an
// account podAccountRefusal refuses among them. An account another exchange setting lists too is
// listingRefusal's to refuse, since it reads them all. New is the second gate, and the session
// name's own form is its to refuse.
func parseJobAccounts(setting, value string) ([]AccountEntry, error) {
	parsed, err := exchange.ParseJobEntries(setting, value, "<service account>=<projects>[=<session>]", podAccountRefusal)
	if err != nil {
		return nil, err
	}
	var entries []AccountEntry
	for _, entry := range parsed {
		entries = append(entries, AccountEntry{Account: entry.Account, Job: entry.Job, Session: entry.Session})
	}
	return entries, nil
}

// listingRefusal refuses a Kubernetes service account that BROKER_EXCHANGE_ACCOUNTS (accounts),
// BROKER_EXCHANGE_READ_ACCOUNTS (reads) and BROKER_EXCHANGE_JOB_ACCOUNTS (jobs) list more than
// once between them. One account has one answer: listed in two settings, it would mint two kinds
// of token. New refuses it too, but only this refusal can name both settings. Each setting's
// parser refuses an account that setting lists twice, so a second listing is in a later setting:
// the refusal names that setting, then the one that lists the account first, then the account,
// and says why a token of the later setting cannot share it. LoadConfig calls it once, after it
// reads all three settings.
func listingRefusal(accounts []AccountEntry, reads []ReadEntry, jobs []AccountEntry) error {
	// listedBy is the setting that lists each account.
	listedBy := make(map[string]string, len(accounts))
	for _, entry := range accounts {
		listedBy[entry.Account] = "BROKER_EXCHANGE_ACCOUNTS"
	}
	// list indexes account by setting, and refuses it when an earlier setting lists it, with
	// reason, which says why a token of setting cannot share it.
	list := func(setting, account, reason string) error {
		if first, listed := listedBy[account]; listed {
			return fmt.Errorf("%s and %s both name the service account %s; %s, so name it in one of them", setting, first, account, reason)
		}
		listedBy[account] = setting
		return nil
	}
	for _, entry := range reads {
		if err := list("BROKER_EXCHANGE_READ_ACCOUNTS", entry.Account, "one account mints one kind of token, a read-only one or one that writes as its person or as the account"); err != nil {
			return err
		}
	}
	for _, entry := range jobs {
		if err := list("BROKER_EXCHANGE_JOB_ACCOUNTS", entry.Account, "one account mints one kind of token, and only a job's names the account as its service and carries projects"); err != nil {
			return err
		}
	}
	return nil
}

// parseAudienceList reads setting's whitespace-separated audiences, BROKER_K8S_OIDC_AUDIENCE, in
// the order given. A value of no audience answers nil, as an unset setting does. It refuses an
// audience given twice, naming setting and the audience, since a listed audience is taken once.
func parseAudienceList(setting, value string) ([]string, error) {
	var audiences []string
	for _, audience := range strings.Fields(value) {
		if slices.Contains(audiences, audience) {
			return nil, fmt.Errorf("%s lists the audience %q twice; list each audience once", setting, audience)
		}
		audiences = append(audiences, audience)
	}
	return audiences, nil
}

// Open builds the Kubernetes provider from this configuration: the cluster BROKER_K8S_OIDC_ISSUER
// names, the exchange's account and read entries, the pod verifiers at BROKER_K8S_OIDC_AUDIENCE
// and BROKER_POD_REGISTRATION_AUDIENCE, and the API's and the NATS auth service's callers at
// their audiences. A broker told about no cluster reads no key set and verifies no pod.
func (c Config) Open(keys identity.Keys) (identity.Opened, error) {
	if c.Issuer != "" {
		var err error
		if c.Keys, err = keys(c.Issuer); err != nil {
			return identity.Opened{}, err
		}
	}
	p, err := New(c)
	if err != nil {
		return identity.Opened{}, err
	}
	built := identity.Opened{Provider: p, Callers: map[identity.Use]identity.CallerVerifier{}}
	if c.Issuer == "" {
		return built, nil
	}
	built.Pods = p.PodVerifier(c.Audiences)
	if c.PodRegistrationAudience != "" {
		built.PodRegistration = p.PodVerifier([]string{c.PodRegistrationAudience})
	}
	built.Callers[identity.UseAPI] = p.CallerVerifier(c.Audiences)
	if c.NATSAudience != "" {
		built.Callers[identity.UseNATS] = p.CallerVerifier([]string{c.NATSAudience})
	}
	return built, nil
}

// Exchanges reports whether a pod exchanges its token: BROKER_EXCHANGE_K8S_AUDIENCE is the
// audience such a token carries, and no pod trades without it.
func (c Config) Exchanges() bool { return c.ExchangeAudience != "" }

// ExchangeFields is what the boot's token-exchange line says of this provider. The job entries
// LoadConfig appends to Accounts are counted apart, under job_accounts, so an operator reads how
// many of each kind of entry the broker took.
func (c Config) ExchangeFields() []any {
	jobs := 0
	for _, entry := range c.Accounts {
		if entry.Job.Listed() {
			jobs++
		}
	}
	return []any{"kubernetes", c.ExchangeAudience != "", "accounts", len(c.Accounts) - jobs, "read_accounts", len(c.Reads), "job_accounts", jobs}
}

// NATSAudienceSet reports whether BROKER_NATS_K8S_AUDIENCE carries a value, which the broker asks
// where it decides whether a BROKER_NATS_* setting is set at all.
func (c Config) NATSAudienceSet() bool { return c.NATSAudience != "" }
