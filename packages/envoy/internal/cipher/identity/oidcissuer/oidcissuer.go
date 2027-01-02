// Package oidcissuer is the identity provider of kind oidc: the workloads of the OIDC issuers a
// broker's configuration lists (BROKER_OIDC_ISSUERS). Each issuer's entry names the claim of its
// tokens that names an account and the claim that names the instance the token was minted for,
// and BROKER_OIDC_ACCOUNTS maps an account to a person or a project as a Kubernetes account's
// exchange entry does. A workload's token is decided as a Kubernetes pod's is, with its instance
// in place of the pod uid, so it trades only for the session registered for that instance. The
// provider names no issuer in its code and asks Google Workspace nothing on any path.
package oidcissuer

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

// Kind is the oidc provider's kind.
const Kind identity.Kind = "oidc"

// SubjectTokenType is the subject token type of an OIDC issuer's token at the exchange.
const SubjectTokenType = oauthwire.SubjectTokenTypeJWT

// AccountPrefix opens every oidc account, oidc:<issuer name>:<account claim value>.
const AccountPrefix = "oidc:"

// tolerance is the window the exchange holds a token's iat and exp to: an issuer mints tokens
// that live minutes, at most an hour.
const tolerance = time.Hour

// Principal is the principal of an oidc account: account:<account>, the spelling of a Kubernetes
// account's, since both are workloads of a listed account.
func Principal(account string) string { return "account:" + account }

// Provider is the oidc identity provider of one configuration.
type Provider struct {
	config   Config
	reads    *issuerReads
	accounts map[string]AccountEntry
	listings []exchange.Listing
}

var _ identity.PodProvider = (*Provider)(nil)

// New builds the provider from c, which LoadConfig has validated; it refuses an account two
// entries list, since a Config built by hand may hold one. It reads nothing: each issuer is read
// when its first token, key or boot needs it.
func New(c Config) (*Provider, error) {
	p := &Provider{config: c, accounts: make(map[string]AccountEntry, len(c.Accounts))}
	if len(c.Issuers) > 0 {
		p.reads = newIssuerReads(c.Issuers, c.WaitArm)
	}
	for i, entry := range c.Accounts {
		where := fmt.Sprintf("%s entry %d, %q", AccountsSetting, i+1, entry.Account)
		if _, listed := p.accounts[entry.Account]; listed {
			return nil, fmt.Errorf("exchange: %s: the account is listed twice, and one account writes as one identity", where)
		}
		p.accounts[entry.Account] = entry
		p.listings = append(p.listings, exchange.Listing{
			Where: where, Principal: Principal(entry.Account), Person: entry.Person, Project: entry.Project, Session: entry.Session,
		})
	}
	return p, nil
}

// Kind is Kind.
func (p *Provider) Kind() identity.Kind { return Kind }

// TokenTypes is the one subject token type where an issuer is listed, and none where none is, so
// a broker that lists none permits the exchange no new subject type. One issuer's type names its
// URL, its audience and its keys; two or more name each issuer with its own keys and audience.
func (p *Provider) TokenTypes() []identity.TokenType {
	if len(p.config.Issuers) == 0 {
		return nil
	}
	tt := identity.TokenType{Name: SubjectTokenType, Tolerance: tolerance, Launcher: identity.LauncherNone}
	if len(p.config.Issuers) == 1 {
		issuer := p.config.Issuers[0]
		tt.Issuer, tt.Audience, tt.Keys = issuer.URL, issuer.Audience, p.reads.keys(issuer.URL)
		return []identity.TokenType{tt}
	}
	for _, issuer := range p.config.Issuers {
		tt.Issuers = append(tt.Issuers, identity.TypeIssuer{URL: issuer.URL, Keys: p.reads.keys(issuer.URL), Audience: issuer.Audience})
	}
	return []identity.TokenType{tt}
}

// Listings are the BROKER_OIDC_ACCOUNTS entries, each under its account's principal.
func (p *Provider) Listings() []exchange.Listing { return slices.Clone(p.listings) }

// Principal is the principal of an oidc account, and "" for an address that is not one.
func (p *Provider) Principal(address string) string {
	if !strings.HasPrefix(address, AccountPrefix) {
		return ""
	}
	return Principal(address)
}

// PodIssuers is the URLs of the listed issuers (identity.Registry.PodsOf).
func (p *Provider) PodIssuers() []string {
	urls := make([]string, len(p.config.Issuers))
	for i, issuer := range p.config.Issuers {
		urls[i] = issuer.URL
	}
	return urls
}

// issuer is the listed issuer whose URL is iss, exactly.
func (p *Provider) issuer(iss string) (Issuer, bool) {
	for _, issuer := range p.config.Issuers {
		if issuer.URL == iss {
			return issuer, true
		}
	}
	return Issuer{}, false
}

// Decide answers a workload's trade. The library has checked the token's signature with its
// issuer's keys, its iss, exp and the lifetime window, and the exchange its audience; Decide
// checks the issuer and audience again, then reads the account and the instance from the claims
// the issuer's entry points at. The account's entry is read second (instanceEntry), so a refusal
// says which of the two to fix. The principal is the account, not the instance: every instance of
// one account is one holder, and what keeps them apart is Instance, which this answers for an
// entry that fixes no session, so the exchange mints nothing under a name unless a registration
// says that instance may use it. An entry that fixes a session answers no Instance and needs no
// registration. The claims are granted as a Kubernetes account entry's are (exchange.Claims.Grant).
func (p *Provider) Decide(trade identity.Trade) (exchange.Claims, error) {
	if trade.TokenType != SubjectTokenType {
		return exchange.Claims{}, fmt.Errorf("oidc: the %s token type is not one this provider decides", trade.TokenType)
	}
	iss, _ := trade.Subject["iss"].(string)
	issuer, ok := p.issuer(iss)
	if !ok {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token's iss names no issuer of %s", oidc.ErrIssuer, IssuersSetting)
	}
	if !hasAudience(trade.Subject["aud"], issuer.Audience) {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token was not minted for %s, the audience of the issuer %s", oidc.ErrAudience, issuer.Audience, issuer.Name)
	}
	account, instance, ok := issuer.read(trade.Subject)
	if !ok {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token's claim %s names no account of the issuer %s", exchange.ErrClaimMissing, issuer.Account, issuer.Name)
	}
	if err := refuseWorkloadPrincipal(p.config.RoleFront, issuer, account, trade.Subject); err != nil {
		return exchange.Claims{}, err
	}
	entry, err := p.instanceEntry(account, instance)
	if err != nil {
		return exchange.Claims{}, err
	}
	name, err := entry.Session.Resolve(trade.Session, account)
	if err != nil {
		return exchange.Claims{}, err
	}
	claims := exchange.Claims{Session: name, Principal: Principal(account)}
	if err := claims.Grant(account, account, entry.Person, entry.Project, exchange.JobProjects{}, trade.Projects); err != nil {
		return exchange.Claims{}, err
	}
	if entry.Session == "" {
		claims.Instance = instance
	}
	return claims, nil
}

func hasAudience(claim any, want string) bool {
	switch audience := claim.(type) {
	case string:
		return audience == want
	case []string:
		return slices.Contains(audience, want)
	case []any:
		return slices.Contains(audience, any(want))
	}
	return false
}

// instanceEntry is the reading of a workload's identity that Decide and Registration both begin
// with: the instance the token must name, refused first (exchange.ErrNoPodBinding), since a token
// that names none proves only that its account exists, and then the entry that lists the account
// (exchange.ErrNoEntry). A registrar and the exchange that reads its row refuse the same workloads
// for the same reasons.
func (p *Provider) instanceEntry(account, instance string) (AccountEntry, error) {
	if instance == "" {
		return AccountEntry{}, noInstance(account)
	}
	return p.entry(account)
}

func (p *Provider) entry(account string) (AccountEntry, error) {
	entry, listed := p.accounts[account]
	if !listed {
		return AccountEntry{}, fmt.Errorf("%w: no %s entry lists the account %s", exchange.ErrNoEntry, AccountsSetting, account)
	}
	return entry, nil
}

// Registration refuses what a registration of an instance's session must refuse before it is
// written: a token that names no instance, an account no entry lists (instanceEntry), an entry
// that fixes a session, whose name is the configuration's and needs no registration, and the
// session names no workload registers (identity.RegisteredSessionRefusal: a Legion daemon's and a
// person's pod's among them), the Kubernetes rule's own checks.
func (p *Provider) Registration(account, instance, session string) error {
	entry, err := p.instanceEntry(account, instance)
	if err != nil {
		return err
	}
	if entry.Session != "" {
		return fmt.Errorf("%w: %s's tokens all name the session %s, which every instance of it may use, so its instances are registered for no name", exchange.ErrSessionFixed, account, entry.Session)
	}
	return identity.RegisteredSessionRefusal(account, session)
}

// IssuerNamed refuses a workload of account whose token the issuer at the URL issuer signed, where
// no entry lists the account (exchange.ErrNoEntry) or that issuer is not the one the account names
// (exchange.ErrIssuerNotNamed). issuer is the URL a registration recorded of the token it verified
// (oauthstore.PodEvidence), so a delegation holds a registered instance to the account's entry and
// issuer as they now stand.
func (p *Provider) IssuerNamed(account, issuer string) error {
	if _, err := p.entry(account); err != nil {
		return err
	}
	named, _, err := parseAccount(account, p.config.Issuers)
	if err != nil || named.URL != issuer {
		return fmt.Errorf("%w: the account %s is of the issuer its name gives, and the registered token is of another", exchange.ErrIssuerNotNamed, account)
	}
	return nil
}

// PodVerifier is the verifier of the issuers' registration tokens, each at its issuer's own
// audience (instanceVerifier), and nil for a provider of no issuer. audiences is the Kubernetes
// provider's argument and is not read: an issuer's tokens carry the one audience its entry names.
func (p *Provider) PodVerifier([]string) identity.PodVerifier {
	if verifier := p.Instances(); verifier != nil {
		return verifier
	}
	return nil
}

var _ identity.InstanceSource = (*Provider)(nil)

// Instances is the instance verifier of the listed issuers, nil where none is listed: the verifier
// the pod-session route reads from the registry (identity.Registry.Instances).
func (p *Provider) Instances() identity.InstanceVerifier {
	if len(p.config.Issuers) == 0 {
		return nil
	}
	verifiers := make([]issuerVerifier, 0, len(p.config.Issuers))
	for _, issuer := range p.config.Issuers {
		verifier, _ := oidc.NewWithKeysForOn(issuer.URL, []string{issuer.Audience}, p.reads.keys(issuer.URL), p.config.Clock)
		verifiers = append(verifiers, issuerVerifier{issuer: issuer, verifier: verifier})
	}
	return instanceVerifier{issuers: verifiers, front: p.config.RoleFront}
}

// refuseWorkloadPrincipal refuses, under an enforcing role front, a token of issuer, whose verified
// claims are claims, that names no subject (identity.RefuseNoSubject); a token of Google's issuer
// that names no verified email or whose email is a workload principal's
// (identity.RefuseGoogleCredential), since its account claim need not be its email; and a token
// whose account claim names a workload principal (identity.RefuseWorkloadCredential). Such a
// principal acts only through the front's mapping of its projected Kubernetes token, whichever
// issuer signed this one.
func refuseWorkloadPrincipal(front rolefront.Front, issuer Issuer, account string, claims map[string]any) error {
	subject, _ := claims["sub"].(string)
	if err := identity.RefuseNoSubject(front, subject); err != nil {
		return err
	}
	if oidc.CanonicalIssuer(issuer.URL) == oidc.GoogleIssuer {
		if err := identity.RefuseGoogleCredential(front, claims); err != nil {
			return err
		}
	}
	_ = identity.RefuseWorkloadCredential(front, strings.TrimPrefix(account, AccountPrefix+issuer.Name+":"))
	return nil
}
