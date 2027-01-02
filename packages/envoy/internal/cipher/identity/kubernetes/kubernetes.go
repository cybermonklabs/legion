// Package kubernetes is the broker's Kubernetes identity provider: a pod's projected
// service-account token, verified against the issuer of the cluster it names, traded at the RFC
// 8693 exchange for the claims an account entry or a read entry gives it, enrolled as the pod it
// is bound to, and presented by a service as an API or NATS caller.
package kubernetes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

// Kind is this provider's kind.
const Kind identity.Kind = "kubernetes"

// SubjectTokenType is the token type a pod's projected token is traded under.
const SubjectTokenType = oauthwire.SubjectTokenTypeKubernetes

// tolerance admits a projected service-account token's whole life. Kubernetes bounds one at 24
// hours, so a shorter window would refuse a freshly minted token outright for expiring too far in
// the future. It is also what a pod-session registration is kept for past its last write
// (oauthstore.PodSessionRetention), since a registration must outlive every token the pod it was
// written for can still present.
const tolerance = 24 * time.Hour

// Config is the clusters this provider trusts, the audiences their tokens are verified at and the
// accounts the exchange lists, as LoadConfig reads them from the broker's environment.
type Config struct {
	// BROKER_K8S_OIDC_ISSUER: the issuers of the Kubernetes ServiceAccount tokens the broker takes,
	// one for each cluster whose pods enroll, log a service in or call its API: comma-separated
	// <name>=<issuer URL> entries, such as first=https://oidc.first.example,second=https://oidc.second.example,
	// each name lowercase letters, digits and hyphens, at most 64, by which an account entry and
	// BROKER_EXCHANGE_K8S_ISSUER name the issuer. One bare issuer URL is also taken, as the list's
	// one issuer, with no name. The broker reads the issuer a token names without trusting it and
	// checks the token against that issuer's keys alone; a token of an issuer the list does not
	// name is refused as a token of another issuer. At boot the broker tries every issuer at once,
	// each for at most 10 seconds, and logs one line for each, giving its name if it has one, its
	// URL and whether it read it; it reads in the background each one it could not, and logs one
	// line more when it reads it. So it boots and serves while an issuer cannot be read, and
	// answers that issuer's tokens 503 ISSUER_UNAVAILABLE until it can. It answers the same to a
	// token whose key it cannot read: a key it does not hold from its last good read of the
	// issuer's key set, while that set cannot be read, which it then reads again at most once in 5
	// seconds; it logs one line when it first answers so for an issuer it had read, and one when
	// it reads that issuer again. A token whose key it holds still verifies. The token exchange
	// takes the tokens of the issuers BROKER_EXCHANGE_K8S_ISSUER names through the same reads,
	// with the same answers, and the NATS auth service a service's token for
	// BROKER_NATS_K8S_AUDIENCE. A malformed entry, two entries of one name or of one URL, a bare URL
	// beside other entries, and an issuer URL holding a user name or a password, an "@" after its
	// host, or a query or a fragment refuse the boot, naming the setting and an entry by its place
	// in the list, never any URL of the value (oidc.IssuerRefusal); a bare URL is refused by the
	// setting alone. Set it with BROKER_K8S_OIDC_AUDIENCE, which lists the audiences of its
	// issuers' tokens the broker takes, or neither, in which case no pod can enroll. Held in the
	// order given.
	Issuers []oidc.NamedIssuer
	// BROKER_K8S_OIDC_AUDIENCE: the audiences a projected service-account token of a cluster
	// BROKER_K8S_OIDC_ISSUER names may carry for the broker to take it, one or more, separated by
	// white space (spaces, tabs or line feeds), such as agent-secrets, or example-pod-new
	// example-pod-old, one list that serves every issuer BROKER_K8S_OIDC_ISSUER names. A token of
	// any listed audience, from any of those issuers, is taken, each as a token of the one audience
	// was before: for a pod's enrolment and its renewals, for a service's token login of
	// BROKER_SERVICE_LOGINS and the registration and release routes (POST
	// /v1/oauth/exchange/pod-sessions and its /release) the service calls with its token, for a
	// caller of BROKER_API_ACCOUNTS, for an edge listener's GET /v1/project-repositories, and as the
	// pod token a registration carries, each from the issuers that route's entry takes. The token
	// exchange (BROKER_EXCHANGE_K8S_AUDIENCE), the NATS auth service and the NATS writer hold
	// (BROKER_NATS_K8S_AUDIENCE) take none of them. A token is checked against the issuer it names
	// and the listed audience it carries, so an expired token of a listed audience is refused as
	// expired, and a token of an audience the setting does not list is refused as before, expired
	// or not. With BROKER_K8S_OIDC_ISSUER set, the broker refuses to start on a value of white space
	// alone, naming the setting; on an audience listed twice, naming the setting and the audience;
	// on a listed audience that BROKER_EXCHANGE_K8S_AUDIENCE, BROKER_POD_REGISTRATION_AUDIENCE or
	// BROKER_NATS_K8S_AUDIENCE names too, one listed alone included, naming both settings, since a
	// token of it would be spendable on both settings' routes; and on a listed audience equal to the
	// URL of an issuer BROKER_K8S_OIDC_ISSUER names, a trailing / on either aside, naming both
	// settings, since the Kubernetes API server takes a token whose audience is its issuer. A
	// deployment lists a second audience only while it moves its callers from one audience to
	// another, and removes the old one once no pod projects a token of it. Held in the order given;
	// nil with neither setting.
	Audiences []string
	// Clock is the present the tokens of PodVerifier and CallerVerifier are judged against for
	// exp (oidc.NewWithKeysForOn): nil, the real clock, as LoadConfig leaves it for every
	// deployment, and a test's clocktest.Fake where the issuer stamps its tokens on that fake. The
	// exchange's subject token (TokenTypes) is not judged on it: the RFC 8693 exchange judges that
	// token's lifetime itself. It is no setting.
	Clock clock.Clock
	// WaitArm is the wait arm of the provider's oidc.IssuerSet, which reads its issuers
	// (oidc.WithWaitArm); identity/boot's Settings.WithWaitArm sets it through WithWaitArm. It is
	// no setting.
	WaitArm oidc.WaitArm
	// BROKER_EXCHANGE_K8S_AUDIENCE: the audience a pod's projected service-account token must carry
	// to be exchanged (RFC 8693) for a Dispatch access token. Its issuers are those of
	// BROKER_K8S_OIDC_ISSUER's issuers that BROKER_EXCHANGE_K8S_ISSUER names, so this needs
	// BROKER_K8S_OIDC_ISSUER; the audience is its own because an exchanging pod projects a token
	// for it beside the one it enrolls with, of an audience BROKER_K8S_OIDC_AUDIENCE lists, so
	// neither token is spendable where the other is: an audience that list holds too refuses the
	// start, naming both settings. So does the URL of an issuer BROKER_K8S_OIDC_ISSUER names, a
	// trailing / on either aside, naming this setting and BROKER_K8S_OIDC_ISSUER, since the
	// Kubernetes API server takes a token whose audience is its issuer. Unset, no pod exchanges.
	ExchangeAudience string
	// BROKER_EXCHANGE_K8S_ISSUER: the names, in BROKER_K8S_OIDC_ISSUER and separated by commas, of
	// the issuers whose tokens the token exchange takes for BROKER_EXCHANGE_K8S_AUDIENCE, such as
	// first,second. The exchange checks a token against the keys of the issuer its iss names, and
	// refuses a token of an issuer this does not name with 400 invalid_request. The broker reads
	// each of these issuers in the background with the rest of the list, so one it cannot read
	// stops no boot, and the exchange answers that issuer's tokens 503 temporarily_unavailable,
	// ISSUER_UNAVAILABLE, until it can. With one issuer in the list this may be left out, and the
	// exchange takes that issuer. The broker refuses to boot, naming this setting, when the
	// exchange's issuers are unclear: BROKER_EXCHANGE_K8S_AUDIENCE set beside two or more issuers
	// and this left out; this naming an issuer the list does not hold, any issuer while the list
	// is one bare URL, an empty name or one issuer twice; and this set without
	// BROKER_EXCHANGE_K8S_AUDIENCE. Held in this setting's order; empty with no exchange audience.
	ExchangeIssuers []oidc.NamedIssuer
	// BROKER_EXCHANGE_ACCOUNTS: the Kubernetes service accounts whose pods exchange their projected
	// token, whitespace-separated <service account>=<project>=<person>[=<session>] entries, such as
	// system:serviceaccount:example-ns:example-worker=EXAMPLE=ada@example.com, or
	// <service account>=<project>=<person>=[<session>]=<issuer name>[,<issuer name>…] entries, such
	// as system:serviceaccount:example-ns:example-worker=EXAMPLE=ada@example.com==first,second. The
	// token minted for a pod of the account names that one project, a project key that
	// exchange.NewSet refuses the start over when it is not one, acts for that person, and writes
	// under the session the entry fixes; an entry that fixes none requires the pod to name its own
	// session. An entry may name no project (<service account>==<person>, or <service
	// account>==<person>==<issuer names> where it names its issuers): the shared public-session
	// account's, whose tokens act for that person and name no project. An entry may name neither a
	// project nor a person (<service account>==, or <service account>====<issuer names> where it
	// names its issuers): an account whose tokens name no person and no project and act as the
	// account itself, which Dispatch records their writes under. An entry naming a project and no
	// person is refused: an entry that names a project names its person, so no account entry's
	// token that names a project is personless. An entry whose fixed session is legion-daemon:<its
	// own project> is a Legion daemon's own: the token minted for its pods holds the OAuth scope
	// legion-status too. Dispatch reads that scope as the proof of the daemon's own token for its
	// step records, its plans and its role-holder publications. No other token the exchange mints
	// holds legion-status, whatever session it carries. Beside one bare issuer URL
	// in BROKER_K8S_OIDC_ISSUER, the session is everything after an entry's third "=" and the entry
	// takes that issuer with no issuer field. Where BROKER_K8S_OIDC_ISSUER holds named entries, an
	// entry names its issuers in a fifth "="-separated field, after its session field (empty for
	// none): the broker reads everything after an entry's third "=" as its session where that holds
	// no "=", and otherwise as the session up to its last "=" and the issuer field after it, so a
	// fixed session that holds "=" is written with the issuer field after it. An entry of three
	// fields fixes no session. The exchange takes the account's token only from the issuers its
	// entry names, and an entry that names none takes the first issuer of BROKER_K8S_OIDC_ISSUER
	// alone, so an entry written for one cluster keeps its meaning while that cluster stays first in
	// the list. A token of an issuer its entry does not name is refused with 400 invalid_request. A
	// namespace's default account is refused, as is an account listed twice. The broker refuses to
	// boot, naming this setting and BROKER_EXCHANGE_K8S_ISSUER, for an entry that names an issuer
	// BROKER_EXCHANGE_K8S_ISSUER does not name, names one issuer twice, or names none while
	// BROKER_EXCHANGE_K8S_ISSUER leaves out the list's first issuer; and, naming this setting, for
	// an entry that gives no issuer field and whose session is only names of BROKER_K8S_OIDC_ISSUER's
	// issuers, separated by commas, since the entry reads that text as its session: its issuers go
	// in the fifth field, after an empty session, <service account>=<project>=<person>==<issuer names>.
	// Needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present.
	// A broker of a build older than the entry naming no person refuses to start on one. Unset, no
	// account exchanges.
	Accounts []AccountEntry
	// BROKER_EXCHANGE_READ_ACCOUNTS: the Kubernetes service accounts whose pods exchange their
	// projected token for one that only reads, whitespace-separated
	// <service account>=<service>=<session> entries, such as
	// system:serviceaccount:example-ns:example-reader=example-reader=example-reader-session, or
	// <service account>=<service>=<session>=<issuer name>[,<issuer name>…] entries, such as
	// system:serviceaccount:example-ns:example-reader=example-reader=example-reader-session=first,second.
	// The token minted for a pod of the account holds only the OAuth scope read, the project scope
	// none, the service and the session, and names no person and no project: Dispatch serves it
	// on each GET route it classes as a read that takes one and on its caller-introspection routes,
	// and refuses it everywhere else. Every other service that reads the broker's tokens, the Envoy
	// listener among them, refuses it. So that token reads everything a read route answers, across
	// every project: issues, documents, asks, comments and the rest, closed and iceboxed ones
	// included. No setting holds a read entry to some projects. Beside one bare issuer URL in
	// BROKER_K8S_OIDC_ISSUER, the session is everything after an entry's second "=" and the entry
	// takes that issuer with no issuer field. Where
	// BROKER_K8S_OIDC_ISSUER holds named entries, an entry names its issuers in a fourth "="-separated
	// field, after its session: the broker reads everything after an entry's second "=" as its
	// session where that holds no "=", and otherwise as the session up to its last "=" and the issuer
	// field after it, so a session that holds "=" is written with the issuer field after it. The
	// exchange mints the account's read-only token only for a token of an issuer its entry names,
	// and an entry that names none takes the first issuer of BROKER_K8S_OIDC_ISSUER alone, as a
	// BROKER_EXCHANGE_ACCOUNTS entry that names none does, so an entry written for one cluster
	// keeps its meaning while that cluster stays first in the list. The same account name in
	// another cluster is another ServiceAccount, so a token of an issuer its entry does not name is
	// refused with 400 invalid_request. A namespace's default account is refused, as is a service
	// that is not lowercase letters, digits and hyphens, at most 64, or is shared, an account
	// listed twice, and an account BROKER_EXCHANGE_ACCOUNTS lists too. The broker refuses to boot,
	// naming this setting, the entry and BROKER_EXCHANGE_K8S_ISSUER, for an entry that names an
	// issuer BROKER_EXCHANGE_K8S_ISSUER does not name, names one issuer twice, or names none while
	// BROKER_EXCHANGE_K8S_ISSUER leaves out the list's first issuer. Needs BROKER_K8S_OIDC_ISSUER
	// and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present. A broker of a build older
	// than this setting does not read it, so it mints those accounts no token at all. Unset, no
	// account exchanges for a read-only token.
	Reads []ReadEntry
	// NATSAudience is BROKER_NATS_K8S_AUDIENCE, the audience a service's projected token must
	// carry at the NATS auth service (the NATS settings' own comment in config.Config documents
	// it with the rest of them); "" verifies no Kubernetes token there.
	NATSAudience string
	// BROKER_POD_REGISTRATION_AUDIENCE: an audience POST /v1/oauth/exchange/pod-sessions accepts for
	// the pod token a registration's body carries, beside the audiences the broker's own
	// BROKER_K8S_OIDC_AUDIENCE lists, one of which a daemon presents today: a token of any of them,
	// verified against the issuer of BROKER_K8S_OIDC_ISSUER that it names, which this needs, names
	// the pod, and an expired one of any of them is 401 POD_TOKEN_EXPIRED. No other route accepts a
	// token of this audience: enrolment and every ServiceAccount login verify at the listed
	// audiences, the token exchange at BROKER_EXCHANGE_K8S_AUDIENCE and the NATS auth service at
	// BROKER_NATS_K8S_AUDIENCE, so a registrar may be handed a pod's token that registers the pod
	// and is spendable nowhere else. Read trimmed. Refused at start, naming it and the other
	// setting, when it equals an audience BROKER_K8S_OIDC_AUDIENCE lists,
	// BROKER_EXCHANGE_K8S_AUDIENCE or BROKER_NATS_K8S_AUDIENCE, each compared when it is set, since
	// a token of it would then be spendable on that setting's routes too; and refused naming it and
	// BROKER_K8S_OIDC_ISSUER when it equals the URL of an issuer that setting names, a trailing / on
	// either aside, since the Kubernetes API server takes a token whose audience is its issuer.
	// Unset, the route accepts the listed audiences alone.
	PodRegistrationAudience string
	// PersonPods is the broker's decision of whom a person's pod acts for (identity.Shared, which
	// WithShared stores): the exchange of a pod no entry lists asks it (personPod). nil exchanges
	// no person's pod.
	PersonPods identity.PersonPods
	// RolesDecide is a broker whose role front decides the exchange family
	// (identity.Shared.RoleFront, identity.RoleExchange): a pod's exchange takes its scope,
	// person, session and issuer from the role front's headers of its token (rolePod), and
	// IssuerNamed reads no entry. It is no setting.
	RolesDecide bool
	// RegistrarsDecide is a broker whose role front decides the registrars family
	// (identity.RoleRegistrars): Registration reads no entry, since the registration route holds
	// the pod's roles to the registrar's. It is no setting.
	RegistrarsDecide bool
	// RoleFront is the broker's role front (identity.Shared.RoleFront): while it enforces, a token
	// that names no subject is refused whatever the families (identity.RefuseNoSubject), since the
	// account is the subject. It is no setting.
	RoleFront rolefront.Front
}

// WithShared is this configuration carrying the broker's decision of whom a person's pod acts
// for (identity.Shared.PersonPods) and whether its role front decides a pod's exchange and its
// registration (identity.Shared.RoleFront, identity.RoleExchange, identity.RoleRegistrars).
func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.PersonPods, c.RolesDecide = shared.PersonPods, shared.RoleFront.Decides(identity.RoleExchange)
	c.RegistrarsDecide = shared.RoleFront.Decides(identity.RoleRegistrars)
	c.RoleFront = shared.RoleFront.Front
	return c
}

// Provider is the Kubernetes identity provider of one configuration.
type Provider struct {
	config Config
	// issuers reads each issuer's discovery document and key set, nil for a provider of no issuer.
	issuers  *issuerReads
	accounts map[string]AccountEntry
	reads    map[string]ReadEntry
	listings []exchange.Listing
}

var _ identity.PodProvider = (*Provider)(nil)

// New validates every entry and builds the provider. It refuses, naming the entry, an account
// that is not a service account's subject, an entry missing what it must name, an account listed
// twice, and an account both an account entry and a read entry list. A session name two entries
// fix is refused where the registry composes every provider's listings
// (exchange.NewSet), with the same words. It refuses too an exchange issuer that is none of the
// issuers. It reads nothing: each issuer is read when its first token, key or boot needs it.
func New(c Config) (*Provider, error) {
	p := &Provider{
		config:   c,
		accounts: make(map[string]AccountEntry, len(c.Accounts)),
		reads:    make(map[string]ReadEntry, len(c.Reads)),
	}
	if len(c.Issuers) > 0 {
		p.issuers = newIssuerReads(oidc.NewIssuerSet(c.Issuers, oidc.DefaultKeysFailureSpacing, oidc.WithWaitArm(c.WaitArm)), c.Issuers)
	}
	for _, issuer := range c.ExchangeIssuers {
		if !slices.Contains(c.Issuers, issuer) {
			return nil, fmt.Errorf("kubernetes: the exchange's issuer %q is none of the issuers BROKER_K8S_OIDC_ISSUER names", issuer.Name)
		}
	}
	for i, entry := range c.Accounts {
		where := fmt.Sprintf("account entry %d, %q", i+1, entry.Account)
		if !oauthwire.AccountSubject.MatchString(entry.Account) {
			return nil, fmt.Errorf("exchange: %s: an account is system:serviceaccount:<namespace>:<name>", where)
		}
		if err := exchange.CheckGrant(where, entry.Person, entry.Project, entry.Job, entry.Session, true); err != nil {
			return nil, err
		}
		if entry.IssueCreatePod != "" {
			switch {
			case entry.Job.Listed():
				return nil, fmt.Errorf("exchange: %s: a job entry cannot carry %s", where, oauthwire.ScopeIssueCreate)
			case entry.Project == "":
				return nil, fmt.Errorf("exchange: %s: %s requires an entry that names one project", where, oauthwire.ScopeIssueCreate)
			case entry.Session != "":
				return nil, fmt.Errorf("exchange: %s: %s cannot be set on an entry that fixes a session (%q)", where, oauthwire.ScopeIssueCreate, entry.Session)
			case isDefaultServiceAccount(entry.Account):
				return nil, DefaultAccountRefusal("exchange: "+where, entry.Account)
			case !PodNameForm(entry.IssueCreatePod):
				return nil, fmt.Errorf("exchange: %s: the %s pod %q is no Kubernetes object name", where, oauthwire.ScopeIssueCreate, entry.IssueCreatePod)
			}
		}
		if _, listed := p.accounts[entry.Account]; listed {
			return nil, fmt.Errorf("exchange: %s: the account is listed twice, and one account writes as one identity", where)
		}
		p.accounts[entry.Account] = entry
		p.listings = append(p.listings, exchange.Listing{
			Where: where, Principal: Principal(entry.Account), Person: entry.Person, Project: entry.Project,
			Session: entry.Session, Job: entry.Job, Issuers: entry.Issuers,
		})
	}
	for i, entry := range c.Reads {
		where := fmt.Sprintf("read entry %d, %q", i+1, entry.Account)
		if !oauthwire.AccountSubject.MatchString(entry.Account) {
			return nil, fmt.Errorf("exchange: %s: an account is system:serviceaccount:<namespace>:<name>", where)
		}
		if strings.TrimSpace(entry.Service) == "" {
			return nil, fmt.Errorf("exchange: %s: the service is required, since a read entry's token names its service and no person", where)
		}
		if !exchange.ValidSession(entry.Session) {
			return nil, fmt.Errorf("exchange: %s: the session is required, since a read entry fixes the session its token names, and %s", where, exchange.SessionRule)
		}
		if _, listed := p.reads[entry.Account]; listed {
			return nil, fmt.Errorf("exchange: %s: the account is listed twice, and one account reads as one identity", where)
		}
		if _, listed := p.accounts[entry.Account]; listed {
			return nil, fmt.Errorf("exchange: %s: an account entry lists the same account, and one account mints one kind of token", where)
		}
		p.reads[entry.Account] = entry
		p.listings = append(p.listings, exchange.Listing{Where: where, Principal: Principal(entry.Account), Session: exchange.FixedSessions(entry.Session), Service: entry.Service, Issuers: entry.Issuers})
	}
	return p, nil
}

// Kind is Kind.
func (p *Provider) Kind() identity.Kind { return Kind }

// TokenTypes is the one subject token type, configured where ExchangeAudience is set: for the one
// issuer the exchange takes, named in Issuer, or for the two or more it takes, each with its own
// keys in Issuers. A pod's projected token is a standing credential its kubelet refreshes, and a
// long-running role exchanges many times with the one it holds, so it is not single use; what
// keeps a token from being spendable outside a pod is the pod binding the decision requires.
func (p *Provider) TokenTypes() []identity.TokenType {
	tt := identity.TokenType{Name: SubjectTokenType, Tolerance: tolerance, Launcher: identity.LauncherNone}
	if p.config.ExchangeAudience == "" {
		return []identity.TokenType{tt}
	}
	tt.Audience = p.config.ExchangeAudience
	switch issuers := p.config.ExchangeIssuers; len(issuers) {
	case 0:
	case 1:
		tt.Issuer, tt.Keys = issuers[0].URL, p.issuers.keys(issuers[0])
	default:
		for _, issuer := range issuers {
			tt.Issuers = append(tt.Issuers, identity.TypeIssuer{URL: issuer.URL, Keys: p.issuers.keys(issuer)})
		}
	}
	return []identity.TokenType{tt}
}

// Listings are the account entries and then the read entries, each under its account's
// principal.
func (p *Provider) Listings() []exchange.Listing {
	return append([]exchange.Listing(nil), p.listings...)
}

// Decide answers a pod's trade (pod).
func (p *Provider) Decide(trade identity.Trade) (exchange.Claims, error) {
	if trade.TokenType != SubjectTokenType {
		return exchange.Claims{}, fmt.Errorf("kubernetes: the %s token type is not one this provider decides", trade.TokenType)
	}
	ctx := trade.Context
	if ctx == nil {
		ctx = context.Background()
	}
	return p.pod(ctx, trade.Token, trade.Subject, trade.Session, trade.Projects)
}

// Principal is the principal of a service account.
func (p *Provider) Principal(address string) string { return Principal(address) }
