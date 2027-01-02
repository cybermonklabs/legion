package oidcissuer

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	// IssuersSetting lists the issuers whose workloads' tokens the broker takes.
	IssuersSetting = "BROKER_OIDC_ISSUERS"
	// AccountsSetting maps the accounts those tokens name to a person or a project.
	AccountsSetting = "BROKER_OIDC_ACCOUNTS"
)

// Issuer is one entry of BROKER_OIDC_ISSUERS, <name>=<issuer URL>=<audience>=<account
// claim>=<instance claim>.
type Issuer struct {
	// Name is the issuer's name, a DNS label, under which an account of it is written
	// (oidc:<name>:<value>).
	Name string
	// URL is the issuer's identifier: a token's iss equals it exactly, and its discovery
	// document names the keys the token is checked against.
	URL string
	// Audience is the audience a token of the issuer carries for this broker, at the token
	// exchange and at the pod-session route alike.
	Audience string
	// Account points at the verified claim that names the token's account, and Instance at the
	// one that names the instance the token was minted for.
	Account, Instance Pointer
}

// AccountEntry is one entry of BROKER_OIDC_ACCOUNTS, <oidc account>=<project>=<person>[=<session>]:
// the fields, order and empty-field meaning of a Kubernetes account's BROKER_EXCHANGE_ACCOUNTS
// entry, with no issuer field, since the account names its issuer.
type AccountEntry struct {
	Account string
	Project string
	Person  string
	Session exchange.FixedSessions
}

// Config is the oidc provider's configuration: the issuers, the accounts, and the wait arm and
// clock its verifiers read keys and times with.
type Config struct {
	// BROKER_OIDC_ISSUERS: the OIDC issuers whose workload tokens the broker takes, at the token
	// exchange and at POST /v1/oauth/exchange/pod-sessions, whitespace-separated
	// <name>=<issuer URL>=<audience>=<account claim>=<instance claim> entries, such as
	// actors=https://actors.example=https://broker.example=/actor.example/space=/actor.example/uid.
	// The name is a DNS label, and an account of the issuer is written
	// oidc:<name>:<account claim value>. The issuer URL is an https origin,
	// https://<host>[:<port>] with no path, which a token's iss equals exactly. The audience is
	// an https origin with no path, query or fragment, which a token of the issuer carries in aud.
	// The two claims are RFC 6901 JSON Pointers into the token's verified claims, and they differ:
	// each points at a string of 1 to 256 printable bytes with no white space, and the instance
	// tells apart the workloads of one account. A name or an issuer URL two entries give is
	// refused. Unset, the broker takes no OIDC issuer's token.
	Issuers []Issuer
	// BROKER_OIDC_ACCOUNTS: the accounts of those issuers whose workloads exchange their tokens,
	// whitespace-separated <oidc account>=<project>=<person>[=<session>] entries, such as
	// oidc:actors:team-a=EXAMPLE=ada@example.com, read as a Kubernetes account's
	// BROKER_EXCHANGE_ACCOUNTS entry is, with no issuer field, since the account names its issuer.
	// Needs BROKER_OIDC_ISSUERS to name that issuer.
	Accounts []AccountEntry
	WaitArm  oidc.WaitArm
	Clock    clock.Clock
	// RoleFront is the broker's role front (identity.Shared.RoleFront, which WithShared stores):
	// under enforce a token whose account claim names a workload principal is refused
	// (identity.RefuseWorkloadCredential), as Google's own paths refuse it. It is no setting.
	RoleFront rolefront.Front
}

var _ identity.SharingConfig = Config{}

// WithShared is this configuration carrying the broker's role front (identity.Shared.RoleFront).
func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.RoleFront = shared.RoleFront.Front
	return c
}

// issuerNameForm is a DNS label: lowercase letters, digits and hyphens, at most 63, beginning
// and ending in a letter or digit.
var issuerNameForm = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// LoadConfig reads BROKER_OIDC_ISSUERS and BROKER_OIDC_ACCOUNTS. Both unset is a broker that takes
// no OIDC issuer's token. It refuses, naming the setting and the entry, what parseIssuers and
// parseAccounts refuse, and BROKER_OIDC_ACCOUNTS set while BROKER_OIDC_ISSUERS names no issuer.
func LoadConfig(getenv func(string) string) (Config, error) {
	issuers, err := parseIssuers(IssuersSetting, getenv(IssuersSetting))
	if err != nil {
		return Config{}, err
	}
	accountsValue := getenv(AccountsSetting)
	if len(issuers) == 0 && strings.TrimSpace(accountsValue) != "" {
		return Config{}, fmt.Errorf("%s names accounts, and %s names no issuer whose tokens could name them; set %s too, or unset %s", AccountsSetting, IssuersSetting, IssuersSetting, AccountsSetting)
	}
	accounts, err := parseAccounts(AccountsSetting, accountsValue, issuers)
	if err != nil {
		return Config{}, err
	}
	return Config{Issuers: issuers, Accounts: accounts}, nil
}

// parseIssuers reads setting's whitespace-separated entries, in order, each exactly five fields
// split on "=": a name (issuerNameForm), an issuer URL (issuerURLRefusal), an audience
// (audienceRefusal), and two JSON Pointers (ParsePointer), the account's claim and the instance's,
// which differ. It refuses, naming setting and the entry's place and never its URL, an entry not
// of that form, a name or a URL two entries give, and what those refusals refuse.
func parseIssuers(setting, value string) ([]Issuer, error) {
	var issuers []Issuer
	for i, text := range strings.Fields(value) {
		entry := fmt.Sprintf("%s entry %d", setting, i+1)
		fields := strings.Split(text, "=")
		if len(fields) != 5 {
			return nil, fmt.Errorf("%s must be <name>=<issuer URL>=<audience>=<account claim>=<instance claim>, five fields joined by =, and it has %d", entry, len(fields))
		}
		name, issuerURL, audience := fields[0], fields[1], fields[2]
		if !issuerNameForm.MatchString(name) {
			return nil, fmt.Errorf("%s names the issuer %q, and a name is a DNS label: lowercase letters, digits and hyphens, at most 63, beginning and ending in a letter or digit", entry, name)
		}
		if err := issuerURLRefusal(entry, issuerURL); err != nil {
			return nil, err
		}
		if err := audienceRefusal(entry, audience); err != nil {
			return nil, err
		}
		account, err := ParsePointer(fields[3])
		if err != nil {
			return nil, fmt.Errorf("%s's account claim %q %w", entry, fields[3], err)
		}
		instance, err := ParsePointer(fields[4])
		if err != nil {
			return nil, fmt.Errorf("%s's instance claim %q %w", entry, fields[4], err)
		}
		if account.String() == instance.String() {
			return nil, fmt.Errorf("%s points its account and its instance at one claim, %s; the instance tells apart the workloads of one account, so it is a claim of its own", entry, account)
		}
		for j, other := range issuers {
			if other.Name == name {
				return nil, fmt.Errorf("%s entries %d and %d give the name %s to two issuers; give each issuer its own", setting, j+1, i+1, name)
			}
			if other.URL == issuerURL {
				return nil, fmt.Errorf("%s entries %d and %d name one issuer URL, as %s and as %s; each issuer is one entry, so name it once", setting, j+1, i+1, other.Name, name)
			}
		}
		issuers = append(issuers, Issuer{Name: name, URL: issuerURL, Audience: audience, Account: account, Instance: instance})
	}
	return issuers, nil
}

// issuerURLRefusal refuses an issuer URL that is not an https origin, https://<host>[:<port>] with
// no path, query, fragment or user name, naming entry and never the URL. The one other form it
// takes is http on the loopback addresses 127.0.0.1 and [::1], which only a test's local issuer
// serves: no deployed issuer listens there.
func issuerURLRefusal(entry, issuer string) error {
	if err := oidc.IssuerRefusal(entry+"'s issuer URL", issuer); err != nil {
		return err
	}
	parsed, err := url.Parse(issuer)
	switch {
	case err != nil || parsed.Host == "" || parsed.Opaque != "":
		return fmt.Errorf("%s's issuer URL is not an absolute URL; it is an https origin, https://<host>[:<port>]", entry)
	case parsed.Path != "" || parsed.RawPath != "":
		return fmt.Errorf("%s's issuer URL has a path; it is an https origin, https://<host>[:<port>], which a token's iss equals exactly", entry)
	case parsed.Scheme == "https":
		return nil
	case parsed.Scheme == "http" && loopbackAddress(parsed.Hostname()):
		return nil
	}
	return fmt.Errorf("%s's issuer URL is not https; it is an https origin, https://<host>[:<port>] (http only on 127.0.0.1 or [::1], a test's local issuer)", entry)
}

// loopbackAddress reports whether host is the literal address 127.0.0.1 or ::1.
func loopbackAddress(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && (ip.Equal(net.IPv4(127, 0, 0, 1)) || ip.Equal(net.IPv6loopback))
}

// audienceRefusal refuses an audience that is not an https origin, https://<host>[:<port>] with no
// path, query, fragment or user name, naming entry and never the audience.
func audienceRefusal(entry, audience string) error {
	parsed, err := url.Parse(audience)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Opaque != "" || parsed.User != nil ||
		parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(audience, "#") {
		return fmt.Errorf("%s's audience is not an https origin, https://<host>[:<port>] with no path, query or fragment", entry)
	}
	return nil
}

// parseAccounts reads setting's whitespace-separated entries, in order,
// <oidc account>=<project>=<person>[=<session>] with the session everything after the third "="
// (exchange.EntryFields), as a Kubernetes account's BROKER_EXCHANGE_ACCOUNTS entry is read. The
// project may be empty with a person (<account>==<person>), whose tokens act for the person and
// name no project, and the person may be empty with it (<account>==), whose tokens act as the
// account itself. It refuses, naming setting and the entry: one not of that form, an account that
// is not oidc:<issuer name>:<value> of an issuer issuers names, with a value a token's claim could
// hold (claimValue), a project with no person, an account listed twice, and what
// exchange.CheckGrant refuses of the entry, and a fixed session a Legion daemon's entry alone
// fixes (exchange.DaemonNamed).
func parseAccounts(setting, value string, issuers []Issuer) ([]AccountEntry, error) {
	var entries []AccountEntry
	seen := map[string]bool{}
	for i, text := range strings.Fields(value) {
		where := fmt.Sprintf("%s entry %d, %q", setting, i+1, text)
		fields, ok := exchange.EntryFields(text, 4)
		if !ok || fields[0] == "" {
			return nil, fmt.Errorf("%s must be <oidc account>=<project>=<person>[=<session>]", where)
		}
		account, project, person, session := fields[0], fields[1], fields[2], fields[3]
		if _, _, err := parseAccount(account, issuers); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if project != "" && person == "" {
			return nil, fmt.Errorf("%s names a project and no person; an entry names no person only when it names no project either (<oidc account>==): an entry that names a project names its person", where)
		}
		if seen[account] {
			return nil, fmt.Errorf("%s names the account %s twice; one account writes as one identity, so name it once", setting, account)
		}
		seen[account] = true
		if err := exchange.CheckGrant(where, person, project, exchange.JobProjects{}, exchange.FixedSessions(session), true); err != nil {
			return nil, err
		}
		if exchange.DaemonNamed(session) {
			return nil, fmt.Errorf("%s fixes a session %s", where, exchange.DaemonSessionRule)
		}
		entries = append(entries, AccountEntry{Account: account, Project: project, Person: person, Session: exchange.FixedSessions(session)})
	}
	return entries, nil
}

// parseAccount reads account as oidc:<issuer name>:<value>: the name of an issuer issuers names,
// and a value a token's claim could hold (claimValue).
func parseAccount(account string, issuers []Issuer) (Issuer, string, error) {
	rest, prefixed := strings.CutPrefix(account, AccountPrefix)
	name, value, named := strings.Cut(rest, ":")
	if !prefixed || !named || name == "" || value == "" {
		return Issuer{}, "", fmt.Errorf("an oidc account is %s<issuer name>:<account claim value>, got %q", AccountPrefix, account)
	}
	if !claimValue(value) {
		return Issuer{}, "", fmt.Errorf("the account %q names a value no token's claim names: one of at most %d bytes, printable, with no white space", account, maxClaimBytes)
	}
	for _, issuer := range issuers {
		if issuer.Name == name {
			return issuer, value, nil
		}
	}
	return Issuer{}, "", fmt.Errorf("the account %q names the issuer %s, which %s does not name", account, name, IssuersSetting)
}

// ParseRegisteredAccount reads account, the pod side of a BROKER_POD_REGISTRARS pair that names an
// oidc account, against the issuers c names. claimed is false for an account that does not open
// oidc:, which another provider reads. setting and text name the refusal of a claimed account
// that is not one (parseAccount) or that no BROKER_OIDC_ACCOUNTS entry lists.
func (c Config) ParseRegisteredAccount(setting, text, account string) (string, bool, error) {
	if !strings.HasPrefix(account, AccountPrefix) {
		return "", false, nil
	}
	if _, _, err := parseAccount(account, c.Issuers); err != nil {
		return "", true, fmt.Errorf("%s names %q: %w", setting, text, err)
	}
	for _, entry := range c.Accounts {
		if entry.Account == account {
			return account, true, nil
		}
	}
	return "", true, fmt.Errorf("%s names %q, whose account %s no %s entry lists, so no token of it is ever registered", setting, text, account, AccountsSetting)
}

// Open builds the provider: it tries every issuer at once and logs a line for each (issuerReads),
// and reads each one it could not in the background until ctx ends. The registry it joins hands
// the verifier of its workloads' registrations to the pod-session route (Provider.Instances). A
// broker told about no issuer reads nothing and verifies no token.
func (c Config) Open(ctx context.Context, _ identity.Keys) (identity.Opened, error) {
	p, err := New(c)
	if err != nil {
		return identity.Opened{}, err
	}
	built := identity.Opened{Provider: p}
	if len(c.Issuers) == 0 {
		return built, nil
	}
	p.reads.boot(ctx)
	go p.reads.run(ctx)
	return built, nil
}

// ExchangeListings is the configuration's exchange listing, validated by the constructor Open
// uses, without reading an issuer.
func (c Config) ExchangeListings() ([]exchange.Listing, error) {
	p, err := New(c)
	if err != nil {
		return nil, err
	}
	return p.Listings(), nil
}

// WithWaitArm is this configuration with arm as its WaitArm (identity.ArmedConfig).
func (c Config) WithWaitArm(arm oidc.WaitArm) identity.ProviderConfig {
	c.WaitArm = arm
	return c
}

// Exchanges reports whether a workload of an issuer exchanges its token: whether any issuer is
// listed.
func (c Config) Exchanges() bool { return len(c.Issuers) > 0 }

// ExchangeFields is what the boot's token-exchange line says of this provider, nothing for a
// broker that lists no issuer, so that line reads as it did before the provider existed.
func (c Config) ExchangeFields() []any {
	if len(c.Issuers) == 0 {
		return nil
	}
	return []any{"oidc_issuers", len(c.Issuers), "oidc_accounts", len(c.Accounts)}
}
