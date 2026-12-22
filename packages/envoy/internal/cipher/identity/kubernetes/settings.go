package kubernetes

import (
	"context"
	"fmt"
	"slices"
	"strconv"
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
	_ identity.ServingConfig      = Config{}
	_ identity.PodsServingConfig  = Config{}
	_ identity.PodAudiencesConfig = Config{}
	_ identity.MentioningConfig   = Config{}
	_ identity.NATSAudienceConfig = Config{}
	_ identity.IssuerNamingConfig = Config{}
	_ identity.ArmedConfig        = Config{}
)

// AccountForm is how a Kubernetes account is written wherever the broker's settings name one.
const AccountForm = "system:serviceaccount:<namespace>:<name>"

// defaultServiceAccount is the account name Kubernetes gives every namespace and runs every pod
// whose spec names no account as.
const defaultServiceAccount = "default"

// LoadConfig reads this provider's own variables from getenv, in the order config.Load read them:
// BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE (each needing the other),
// BROKER_EXCHANGE_K8S_AUDIENCE, BROKER_EXCHANGE_K8S_ISSUER, BROKER_EXCHANGE_ACCOUNTS,
// BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS,
// BROKER_EXCHANGE_ISSUE_CREATE_PODS, BROKER_NATS_K8S_AUDIENCE and
// BROKER_POD_REGISTRATION_AUDIENCE. The job entries join Accounts after BROKER_EXCHANGE_ACCOUNTS'
// own, so New numbers a job entry after every other account entry.
func LoadConfig(getenv func(string) string) (Config, error) {
	value, audience, err := oidc.PairFromEnv(getenv, "BROKER_K8S_OIDC_ISSUER", "BROKER_K8S_OIDC_AUDIENCE")
	if err != nil {
		return Config{}, err
	}
	issuers, err := oidc.ParseNamedIssuers("BROKER_K8S_OIDC_ISSUER", value)
	if err != nil {
		return Config{}, err
	}
	audiences, err := parseAudienceList("BROKER_K8S_OIDC_AUDIENCE", audience)
	if err != nil {
		return Config{}, err
	}
	c := Config{
		Issuers:          issuers,
		Audiences:        audiences,
		ExchangeAudience: strings.TrimSpace(getenv("BROKER_EXCHANGE_K8S_AUDIENCE")),
		NATSAudience:     strings.TrimSpace(getenv("BROKER_NATS_K8S_AUDIENCE")),
	}
	if c.ExchangeAudience != "" && len(c.Issuers) == 0 {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_K8S_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, the cluster whose pods carry it")
	}
	if c.ExchangeIssuers, err = exchangeIssuers(strings.TrimSpace(getenv("BROKER_EXCHANGE_K8S_ISSUER")), c.ExchangeAudience, c.Issuers); err != nil {
		return Config{}, err
	}
	if c.Accounts, err = parseAccounts("BROKER_EXCHANGE_ACCOUNTS", getenv("BROKER_EXCHANGE_ACCOUNTS"), c.Issuers, c.ExchangeIssuers); err != nil {
		return Config{}, err
	}
	if len(c.Accounts) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	if c.Reads, err = parseReadAccounts("BROKER_EXCHANGE_READ_ACCOUNTS", getenv("BROKER_EXCHANGE_READ_ACCOUNTS"), c.Issuers, c.ExchangeIssuers); err != nil {
		return Config{}, err
	}
	if len(c.Reads) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_READ_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	// BROKER_EXCHANGE_JOB_ACCOUNTS: the Kubernetes service accounts whose pods run a job that
	// writes for no person, whitespace-separated <service account>=<projects>[=<session>] entries,
	// such as system:serviceaccount:example-ns:example-job=EXAMPLE or
	// system:serviceaccount:example-ns:example-sweeper=public,PRIVA,PRIVB=example-sweeper, or
	// <service account>=<projects>=[<session>]=<issuer name>[,<issuer name>…] entries, such as
	// system:serviceaccount:example-ns:example-job=EXAMPLE==first,second. The projects are one
	// project key, or public followed by ,<key> for each of at most 16 private projects, the keys
	// in any order, public counting toward none (exchange.ParseJobProjects). The token minted for a
	// pod of the account names the account as its service and no person, holds no OAuth scope, so
	// a route that needs one refuses it before Dispatch's project check runs, and carries the
	// entry's projects whatever the exchange request names: the project scope named and its one
	// project, for which that check judges the token as it judges a person's named token for that
	// project, or the project scope public and the private projects, beside which it reaches every
	// public project. At this release Dispatch does not read a public token's list, so such a token
	// writes wherever a token that names no project may. A request may name no project or only
	// projects of the entry, and one naming any other is refused. It writes under the session the
	// entry fixes; an entry that fixes none requires the pod to name its own session, which a
	// registration (BROKER_POD_REGISTRARS) may choose for it. Beside one bare issuer URL in
	// BROKER_K8S_OIDC_ISSUER, the session is everything after an entry's second "=" and the entry
	// takes that issuer with no issuer field. Where BROKER_K8S_OIDC_ISSUER holds named entries, an
	// entry names its issuers in a fourth "="-separated field, after its session field (empty for
	// none): the broker reads everything after an entry's second "=" as its session where that holds
	// no "=", and otherwise as the session up to its last "=" and the issuer field after it, so a
	// fixed session that holds "=" is written with the issuer field after it. An entry of two fields
	// fixes no session. The exchange takes the account's token only from the issuers its entry names,
	// and an entry that names none takes the first issuer of BROKER_K8S_OIDC_ISSUER alone, as a
	// BROKER_EXCHANGE_ACCOUNTS entry that names none does, so an entry written for one cluster keeps
	// its meaning while that cluster stays first in the list. A token of an issuer its entry does not
	// name is refused with 400 invalid_request. Refused at start, naming the setting and the entry:
	// an entry not of that form, with a blank account or, beside named issuers, an empty issuer
	// field; an account that is not system:serviceaccount:<namespace>:<name>, or is a namespace's
	// default account; an account listed twice; projects of any other spelling; an account
	// BROKER_EXCHANGE_ACCOUNTS or BROKER_EXCHANGE_READ_ACCOUNTS lists too, since one account has one
	// answer; and an account BROKER_POD_OPERATORS maps to a person. The broker refuses to boot,
	// naming this setting and BROKER_EXCHANGE_K8S_ISSUER, for an entry that names an issuer
	// BROKER_EXCHANGE_K8S_ISSUER does not name, names one issuer twice, or names none while
	// BROKER_EXCHANGE_K8S_ISSUER leaves out the list's first issuer; and, naming this setting, for an
	// entry that gives no issuer field and whose session is only names of BROKER_K8S_OIDC_ISSUER's
	// issuers, separated by commas, since the entry reads that text as its session: its issuers go in
	// the fourth field, after an empty session, <service account>=<projects>==<issuer names>. Needs
	// BROKER_K8S_OIDC_ISSUER and
	// BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present. A broker of a build older than
	// this setting does not read it, so it mints those accounts no token at all. Unset, no account
	// exchanges for a job's token.
	jobs, err := parseJobAccounts("BROKER_EXCHANGE_JOB_ACCOUNTS", getenv("BROKER_EXCHANGE_JOB_ACCOUNTS"), c.Issuers, c.ExchangeIssuers)
	if err != nil {
		return Config{}, err
	}
	if len(jobs) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_JOB_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	if err := listingRefusal(c.Accounts, c.Reads, jobs); err != nil {
		return Config{}, err
	}
	// BROKER_EXCHANGE_ISSUE_CREATE_PODS: for each listed Kubernetes service account, the name of
	// the one pod of it whose exchanged tokens hold the OAuth scope issue-create when not narrowed
	// to reading, such as a project's controller pod among the project's issue pods, which all run
	// as one account. Whitespace-separated <account>=<pod name> pairs, such as
	// system:serviceaccount:example-ns:example-worker=example-project-controller. The exchange
	// reads the pod's name from the token's signed claims (kubernetes.io → pod → name), which the
	// Kubernetes API server binds to the pod's UID and account when it mints the token. The
	// exchange grants issue-create only when the trade proves the key bound to its live
	// registration (oauth's registeredPodSession). A registration without a key can still trade
	// but grants no issue-create. A pod with no live registration or that proves a different key
	// from the one its registration names cannot trade. The name is interpreted in the account's
	// namespace on each cluster whose issuer that account entry accepts. In each such cluster,
	// the account must not let its other pods read the named pod's token or key, including by
	// exec, attach, ephemeral containers, or access to its node. The account must not let them
	// create a pod of that name as the account or mint a token bound to it (serviceaccounts/token).
	// Each listed account must match an entry already in BROKER_EXCHANGE_ACCOUNTS that
	// names one project and a person and fixes no session, so the pod keeps its own dynamic
	// session across resume and fresh-session replacement while Dispatch holds its issue-create
	// grant strictly to that one project. Refused at start, naming this setting and the pair: a
	// pair that is not <account>=<pod name>; an account that is not
	// system:serviceaccount:<namespace>:<name>, or is a namespace's default account; a pod name
	// that is no Kubernetes object name (PodNameForm); an account named twice; an account not
	// listed in BROKER_EXCHANGE_ACCOUNTS (including one listed only in
	// BROKER_EXCHANGE_READ_ACCOUNTS or BROKER_EXCHANGE_JOB_ACCOUNTS); and a matching
	// BROKER_EXCHANGE_ACCOUNTS entry that names no project or fixes a session. An entry that names
	// a project names its person, so every entry this setting marks names one. Needs
	// BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present.
	// Unset, no pod is granted issue-create.
	issueCreate, err := parseIssueCreatePods("BROKER_EXCHANGE_ISSUE_CREATE_PODS", getenv("BROKER_EXCHANGE_ISSUE_CREATE_PODS"))
	if err != nil {
		return Config{}, err
	}
	if len(issueCreate) > 0 && c.ExchangeAudience == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_ISSUE_CREATE_PODS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present")
	}
	if err := markIssueCreatePods("BROKER_EXCHANGE_ISSUE_CREATE_PODS", issueCreate, c.Accounts, c.Reads, jobs); err != nil {
		return Config{}, err
	}
	c.Accounts = append(c.Accounts, jobs...)
	if c.NATSAudience != "" && len(c.Issuers) == 0 {
		return Config{}, fmt.Errorf("BROKER_NATS_K8S_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, whose projected tokens a service presents to the NATS auth service")
	}
	c.PodRegistrationAudience = strings.TrimSpace(getenv("BROKER_POD_REGISTRATION_AUDIENCE"))
	if c.PodRegistrationAudience != "" && len(c.Issuers) == 0 {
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

// issuerAudience refuses an audience of the clusters' tokens that is the URL of an issuer
// BROKER_K8S_OIDC_ISSUER names. It compares each audience BROKER_K8S_OIDC_AUDIENCE lists,
// BROKER_EXCHANGE_K8S_AUDIENCE, BROKER_NATS_K8S_AUDIENCE and BROKER_POD_REGISTRATION_AUDIENCE,
// each where it is set, with each issuer's URL, any trailing / removed from both, since a trailing
// / names the same issuer URL, and refuses the first equal one, naming the setting,
// BROKER_K8S_OIDC_ISSUER and the issuer's name where it has one, and never a URL or a token. Every
// issuer is a cluster's Kubernetes API server, and one takes a ServiceAccount token whose audience
// is its issuer (its --api-audiences defaults to its --service-account-issuer), so each token of
// that audience a pod of that cluster sends the broker or the hub would be a Kubernetes API token of
// its account too. LoadConfig asks it before audienceClash, so a configuration that also names one
// audience in two settings is refused for the issuer, the mistake that reaches beyond the broker.
func (c Config) issuerAudience() error {
	issuerOf := func(audience string) (oidc.NamedIssuer, bool) {
		if audience == "" {
			return oidc.NamedIssuer{}, false
		}
		for _, issuer := range c.Issuers {
			if strings.TrimRight(issuer.URL, "/") == strings.TrimRight(audience, "/") {
				return issuer, true
			}
		}
		return oidc.NamedIssuer{}, false
	}
	refusal := func(setting string, issuer oidc.NamedIssuer) error {
		named := "the issuer BROKER_K8S_OIDC_ISSUER names"
		if issuer.Name != "" {
			named += " " + strconv.Quote(issuer.Name)
		}
		return fmt.Errorf("%s %s, a trailing / aside: the Kubernetes API server takes a ServiceAccount token whose audience is its issuer, so a token of it would be a Kubernetes API token of its account too; give the setting an audience of its own", setting, named)
	}
	for _, listed := range c.Audiences {
		if issuer, is := issuerOf(listed); is {
			return refusal("BROKER_K8S_OIDC_AUDIENCE lists", issuer)
		}
	}
	for _, single := range []struct{ setting, audience string }{
		{"BROKER_EXCHANGE_K8S_AUDIENCE", c.ExchangeAudience},
		{"BROKER_NATS_K8S_AUDIENCE", c.NATSAudience},
		{"BROKER_POD_REGISTRATION_AUDIENCE", c.PodRegistrationAudience},
	} {
		if issuer, is := issuerOf(single.audience); is {
			return refusal(single.setting+" is", issuer)
		}
	}
	return nil
}

// audienceClash refuses an audience of the clusters' tokens that two settings name, naming both:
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
	case use == identity.UseAPI && len(c.Issuers) == 0 && site.Edge:
		return fmt.Errorf("%s entry %q names a Kubernetes service account as an edge listener, which needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens it presents", site.Setting, site.Entry)
	case use == identity.UseAPI && len(c.Issuers) == 0:
		return fmt.Errorf("%s names a Kubernetes service account, which needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens its callers present", site.Setting)
	case use == identity.UseNATS && c.NATSAudience == "":
		return fmt.Errorf("%s lists %s, a Kubernetes account, and BROKER_NATS_K8S_AUDIENCE is unset, so its token could not be verified", site.Setting, site.Entry)
	}
	return nil
}

// PodsServed is the sentence a setting about pods needs when this provider trusts no cluster: a
// pod's token could be verified against nothing.
func (c Config) PodsServed(setting string) error {
	if len(c.Issuers) > 0 {
		return nil
	}
	// Each setting's own words, which an operator greps for: the registrars' names what its pods'
	// tokens are verified against as well, since it lists both sides.
	if setting == "BROKER_POD_REGISTRARS" {
		return fmt.Errorf("%s needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens its registrars log in with and its pods' tokens are verified against", setting)
	}
	return fmt.Errorf("%s needs BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE, whose tokens its accounts log in with", setting)
}

// PodAudiences is every audience this provider takes a pod's token for, each once: Audiences
// (BROKER_K8S_OIDC_AUDIENCE), then ExchangeAudience (BROKER_EXCHANGE_K8S_AUDIENCE) where it is set
// and not among them.
func (c Config) PodAudiences() []string {
	audiences := slices.Clone(c.Audiences)
	if c.ExchangeAudience != "" && !slices.Contains(audiences, c.ExchangeAudience) {
		audiences = append(audiences, c.ExchangeAudience)
	}
	return audiences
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

// parseAccounts reads setting's whitespace-separated entries, the identities
// BROKER_EXCHANGE_ACCOUNTS lists, in order: beside one bare issuer URL (or none),
// <service account>=<project>=<person>[=<session>] entries with the session everything after the
// third "=" (exchange.EntryFields) and no issuer field; beside named issuers, also
// <service account>=<project>=<person>=[<session>]=<issuer name>[,<issuer name>…] entries
// (exchange.EntryIssuerFields). The project may be empty (<service account>==<person>), which is
// the shared public-session account's entry: its named tokens act for the person and name no
// project. The person may be empty with it (<service account>==), an account whose tokens act as
// the account itself. Each entry's issuers are exchangeEntryIssuers' answer over issuers,
// BROKER_K8S_OIDC_ISSUER, and exchangeTakes, the issuers BROKER_EXCHANGE_K8S_ISSUER names. It
// refuses, naming the entry: one not of that form, with a blank account, or naming a project and
// no person, since an entry that names a project names its person, so no account entry's token
// that names a project is personless; an account that is not AccountForm, or a namespace's default
// account (podAccountRefusal); an account listed twice, since one account writes as one identity;
// and what exchangeEntryIssuers refuses. New is the second gate, and the session name's own form
// is its to refuse.
func parseAccounts(setting, value string, issuers, exchangeTakes []oidc.NamedIssuer) ([]AccountEntry, error) {
	var entries []AccountEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields, names, ok := exchangeEntryFields(text, 4, issuers)
		if !ok || fields[0] == "" {
			return nil, accountIssuerForm.notOfForm(setting, text, issuers)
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
		taken, err := exchangeEntryIssuers(setting, text, fields[3], accountIssuerForm, names, issuers, exchangeTakes)
		if err != nil {
			return nil, err
		}
		entries = append(entries, AccountEntry{Account: fields[0], Project: fields[1], Person: fields[2], Session: fields[3], Issuers: taken})
	}
	return entries, nil
}

// parseReadAccounts reads setting's whitespace-separated entries, the read entries
// BROKER_EXCHANGE_READ_ACCOUNTS lists, in order: beside one bare issuer URL (or none),
// <service account>=<service>=<session> entries with every field required and the session
// everything after the second "=" (exchange.EntryFields); beside named issuers, also
// <service account>=<service>=<session>=<issuer name>[,<issuer name>…] entries
// (exchange.EntryIssuerFields). Each entry's issuers are exchangeAccountIssuers' answer, as a
// BROKER_EXCHANGE_ACCOUNTS entry's are. It refuses, naming the setting and the entry: one with
// fewer than three fields, a blank one or, beside named issuers, an empty issuer field; an account
// that is not AccountForm, or a namespace's default account (podAccountRefusal); a service that is
// not a service's name, or is policy.OwnerShared; an account listed twice, since one account reads
// as one identity; and what exchangeAccountIssuers refuses. An account BROKER_EXCHANGE_ACCOUNTS
// lists too is listingRefusal's to refuse, since it reads both settings.
func parseReadAccounts(setting, value string, issuers, exchangeTakes []oidc.NamedIssuer) ([]ReadEntry, error) {
	var entries []ReadEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		// An entry with no session comes back with a blank one, which the blank check refuses as
		// it refuses any other blank field: a read entry's session is required.
		fields, names, ok := exchangeEntryFields(text, 3, issuers)
		if !ok || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return nil, readIssuerForm.notOfForm(setting, text, issuers)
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
		taken, err := exchangeAccountIssuers(setting, text, readIssuerForm, names, issuers, exchangeTakes)
		if err != nil {
			return nil, err
		}
		entries = append(entries, ReadEntry{Account: account, Service: service, Session: session, Issuers: taken})
	}
	return entries, nil
}

// parseJobAccounts reads setting's whitespace-separated entries, the job accounts
// BROKER_EXCHANGE_JOB_ACCOUNTS lists, in order: beside one bare issuer URL (or none),
// <service account>=<projects>[=<session>] entries with the session everything after the second
// "="; beside named issuers, also
// <service account>=<projects>=[<session>]=<issuer name>[,<issuer name>…] entries, each split by
// exchangeEntryFields and read by exchange.ParseJobEntriesSplitBy, with its projects as Job and
// no person and no project. Each entry's issuers are exchangeEntryIssuers' answer, as a
// BROKER_EXCHANGE_ACCOUNTS entry's are. It refuses what the entry parser refuses, an entry not of
// the form in jobIssuerForm's words and an account podAccountRefusal refuses among them, and what
// exchangeEntryIssuers refuses. An account another exchange setting lists too is listingRefusal's
// to refuse, since it reads them all. New is the second gate, and the session name's own form is
// its to refuse.
func parseJobAccounts(setting, value string, issuers, exchangeTakes []oidc.NamedIssuer) ([]AccountEntry, error) {
	parsed, err := exchange.ParseJobEntriesSplitBy(setting, value, podAccountRefusal,
		func(text string) ([]string, []string, bool) { return exchangeEntryFields(text, 3, issuers) },
		func(text string) error { return jobIssuerForm.notOfForm(setting, text, issuers) })
	if err != nil {
		return nil, err
	}
	var entries []AccountEntry
	for _, entry := range parsed {
		taken, err := exchangeEntryIssuers(setting, entry.Text, entry.Session, jobIssuerForm, entry.IssuerNames, issuers, exchangeTakes)
		if err != nil {
			return nil, err
		}
		entries = append(entries, AccountEntry{Account: entry.Account, Job: entry.Job, Session: entry.Session, Issuers: taken})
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

// issueCreatePod is one pair of BROKER_EXCHANGE_ISSUE_CREATE_PODS: an account and the name of the
// one pod of it whose tokens hold issue-create.
type issueCreatePod struct{ account, pod string }

// parseIssueCreatePods reads setting's whitespace-separated <account>=<pod name> pairs,
// BROKER_EXCHANGE_ISSUE_CREATE_PODS, in order. It refuses, naming setting and the pair or the
// account: a pair with no = or an empty side, an account that is not AccountForm or is a
// namespace's default account (podAccountRefusal), a pod name that is not PodNameForm, and an
// account named twice, since one account's tokens name one pod that holds the scope.
func parseIssueCreatePods(setting, value string) ([]issueCreatePod, error) {
	var pairs []issueCreatePod
	seen := map[string]bool{}
	for _, pair := range strings.Fields(value) {
		account, pod, ok := strings.Cut(pair, "=")
		if !ok || account == "" || pod == "" {
			return nil, fmt.Errorf("%s names %q, which is not <account>=<pod name>", setting, pair)
		}
		if err := podAccountRefusal(setting, account, account); err != nil {
			return nil, err
		}
		if !PodNameForm(pod) {
			return nil, fmt.Errorf("%s names the pod %q for the service account %s, which is no Kubernetes object name (labels of lowercase letters, digits and -, each beginning and ending in a letter or digit, joined by dots, at most 253 bytes)", setting, pod, account)
		}
		if seen[account] {
			return nil, fmt.Errorf("%s names the service account %s twice; name each account once, with its one pod", setting, account)
		}
		seen[account] = true
		pairs = append(pairs, issueCreatePod{account: account, pod: pod})
	}
	return pairs, nil
}

// markIssueCreatePods sets each pair's pod as IssueCreatePod on the account's
// BROKER_EXCHANGE_ACCOUNTS entry. It refuses, naming setting and the account, an account no entry
// of accounts lists (naming BROKER_EXCHANGE_READ_ACCOUNTS or BROKER_EXCHANGE_JOB_ACCOUNTS where
// reads or jobs list it) and an account whose entry names no project or fixes a session. An entry
// that names a project names its person (parseAccounts), so every entry it marks names one.
func markIssueCreatePods(setting string, pairs []issueCreatePod, accounts []AccountEntry, reads []ReadEntry, jobs []AccountEntry) error {
	if len(pairs) == 0 {
		return nil
	}
	index := make(map[string]int, len(accounts))
	for i, entry := range accounts {
		index[entry.Account] = i
	}
	for _, pair := range pairs {
		account := pair.account
		i, listed := index[account]
		if !listed {
			var other string
			switch {
			case slices.ContainsFunc(reads, func(entry ReadEntry) bool { return entry.Account == account }):
				other = "BROKER_EXCHANGE_READ_ACCOUNTS"
			case slices.ContainsFunc(jobs, func(entry AccountEntry) bool { return entry.Account == account }):
				other = "BROKER_EXCHANGE_JOB_ACCOUNTS"
			default:
				return fmt.Errorf("%s names the service account %s, which no BROKER_EXCHANGE_ACCOUNTS entry lists; list it in BROKER_EXCHANGE_ACCOUNTS with one project and a person and no fixed session first", setting, account)
			}
			return fmt.Errorf("%s names the service account %s, which is listed in %s and not BROKER_EXCHANGE_ACCOUNTS; only a pod of a BROKER_EXCHANGE_ACCOUNTS entry naming one project and a person with no fixed session may hold %s", setting, account, other, oauthwire.ScopeIssueCreate)
		}
		entry := &accounts[i]
		switch {
		case entry.Project == "":
			return fmt.Errorf("%s names the service account %s, whose BROKER_EXCHANGE_ACCOUNTS entry names no project; %s requires an entry bound to one project", setting, account, oauthwire.ScopeIssueCreate)
		case entry.Session != "":
			return fmt.Errorf("%s names the service account %s, whose BROKER_EXCHANGE_ACCOUNTS entry fixes the session %q; %s requires an entry with no fixed session", setting, account, entry.Session, oauthwire.ScopeIssueCreate)
		}
		entry.IssueCreatePod = pair.pod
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

// Open builds the Kubernetes provider from this configuration: the clusters BROKER_K8S_OIDC_ISSUER
// names, the exchange's account and read entries, the pod verifiers at BROKER_K8S_OIDC_AUDIENCE
// and BROKER_POD_REGISTRATION_AUDIENCE, and the API's and the NATS auth service's callers at
// their audiences, every one of them on one oidc.IssuerSet, and the issuers themselves, which a
// row that records one is read against. It tries every issuer at once and logs a line for each
// (issuerReads.boot), and reads each one it could not in the background until ctx ends
// (issuerReads.run): an issuer it cannot read refuses no boot, and keys reads none of them. A
// broker told about no cluster reads nothing and verifies no pod.
func (c Config) Open(ctx context.Context, _ identity.Keys) (identity.Opened, error) {
	p, err := New(c)
	if err != nil {
		return identity.Opened{}, err
	}
	built := identity.Opened{Provider: p, Callers: map[identity.Use]identity.CallerVerifier{}}
	if len(c.Issuers) == 0 {
		return built, nil
	}
	p.issuers.boot(ctx)
	go p.issuers.run(ctx)
	built.Pods, built.Issuers = p.PodVerifier(c.Audiences), slices.Clone(c.Issuers)
	if c.PodRegistrationAudience != "" {
		built.PodRegistration = p.PodVerifier([]string{c.PodRegistrationAudience})
	}
	built.Callers[identity.UseAPI] = p.CallerVerifier(c.Audiences)
	if c.NATSAudience != "" {
		built.Callers[identity.UseNATS] = p.CallerVerifier([]string{c.NATSAudience})
	}
	return built, nil
}

// WithWaitArm is this configuration with arm as its WaitArm (identity.ArmedConfig), as
// identity/boot's Settings.WithWaitArm hands it over.
func (c Config) WithWaitArm(arm oidc.WaitArm) identity.ProviderConfig {
	c.WaitArm = arm
	return c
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
