// Package identity holds what every caller identity provider of the broker implements and what
// every consumer of one reads: a provider's kind, the token types it adds to the RFC 8693
// exchange, the caller verifier the broker's API and NATS auth service authenticate its tokens
// with, the exchange decision for its claims, and the principal and subject strings it writes.
//
// Each provider is one package beside this one (identity/kubernetes, identity/google,
// identity/github), and a build's providers are listed in identity/boot, one file per provider
// behind a build tag. Nothing outside a provider's package names its kind: the exchange, the
// API's callers, the NATS auth service and the enrollment service ask a Registry.
package identity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc"
)

// Kind names one identity provider: "kubernetes", "google", "github".
type Kind string

// Account is an identity a provider verified, as the broker's settings name it: a Kubernetes
// service account's subject, a Google service account's email address, a workflow's
// <repository>/<path>@<ref>. Two accounts of different kinds never compare equal, however they
// are spelled.
type Account struct {
	Kind    Kind
	Address string
}

// Caller is a verified caller token: the account it names, its own `sub`, the issuer that signed
// it, and the times its registered claims give it (IssuedAt zero for a token with no iat).
type Caller struct {
	Account Account
	Subject string
	// Issuer is the name the provider's settings give the issuer that signed the token: empty
	// from a provider of one issuer, and for an issuer its settings name by its URL alone.
	Issuer   string
	IssuedAt time.Time
	Pod      PodIdentity
	Expiry   time.Time
}

// PodIdentity is the signed identity of a Kubernetes workload, not a container or process.
// The issuer URL keeps the identity unambiguous if a configured issuer alias changes.
type PodIdentity struct {
	IssuerURL, Account, Namespace, Name, UID string
}

func (p PodIdentity) Bound() bool {
	return p.IssuerURL != "" && p.Account != "" && p.Namespace != "" && p.Name != "" && p.UID != ""
}

// CallerVerifier verifies one provider's tokens for one audience, for a caller of the broker's
// API or of the NATS auth service.
type CallerVerifier interface {
	Kind() Kind
	// TakesIssuer reports whether iss, a token's iss read without trusting it, is the URL of an
	// issuer whose tokens this verifier checks, which the NATS auth service picks a verifier by.
	TakesIssuer(iss string) bool
	// VerifyCaller verifies raw for this verifier's audience. An error matching oidc.ErrIssuer
	// is another issuer's token; *NoAccountError is a sound token that names no account.
	VerifyCaller(ctx context.Context, raw string) (Caller, error)
}

// NoAccountError is a token whose issuer, audience, signature and expiry all hold but which names
// no account its provider reads one from. Reason says why, in the words an API caller is told
// (401 ACCOUNT_TOKEN_INVALID); Brief says it in the few words the NATS auth service logs the
// refused connection with.
type NoAccountError struct{ Reason, Brief string }

func (e *NoAccountError) Error() string { return e.Reason }

// KeySource answers the public key a token's header names: *oidc.Keys is one, reading the
// issuer's published set.
type KeySource = oidc.KeySource

// Launcher says what launcher credential a trade of a token type mints beside its access token.
type Launcher int

const (
	// LauncherNone mints none: a pod's and a workflow run's trade.
	LauncherNone Launcher = iota
	// LauncherMachine mints the machine's own credential, which acts for no person.
	LauncherMachine
	// LauncherSignIn mints a person's sign-in credential on a machine, which acts for that person
	// and is held to the sign-in it records.
	LauncherSignIn
)

// TokenType is one token type a provider adds to the exchange. Name is the URN a request names it
// by. Issuer, Audience and Keys are the issuer its tokens come from, the audience they must
// carry, and the issuer's published keys: all three set is a configured type the exchange
// registers, none set a type the broker was not told about, whose tokens the library refuses
// before any handler runs. A type whose tokens come from two or more issuers names them in
// Issuers, each with its own keys, in place of Issuer and Keys: a token of it is checked against
// the keys of the issuer its iss names, and one whose iss names none of them is refused before
// any key is read.
type TokenType struct {
	Name, Issuer, Audience string
	Keys                   KeySource
	// Issuers is the type's issuers where it has two or more, in the order the provider's
	// settings name them; nil for a type of one issuer or of none.
	Issuers []TypeIssuer
	// SingleUse refuses a token presented twice (its jti), for a token minted per request.
	SingleUse bool
	// Tolerance is the lifetime window the library holds a token's iat and exp to.
	Tolerance time.Duration
	// ActorOnly is a type registered as an actor token type only, which no trade presents as its
	// subject.
	ActorOnly bool
	// Actor is the actor token type a trade of this subject type carries, "" for none. A trade
	// of a type with no actor never reads the request's actor token.
	Actor string
	// Launcher is the launcher credential a trade of this type mints.
	Launcher Launcher
}

// TypeIssuer is one issuer of a token type of several (TokenType.Issuers): the URL its tokens
// name as their iss, and its published keys.
type TypeIssuer struct {
	URL  string
	Keys KeySource
}

// Configured reports whether the broker was told about this type's issuer at all.
func (t TokenType) Configured() bool {
	return t.Issuer != "" || len(t.Issuers) > 0 || t.Audience != "" || t.Keys != nil
}

// Validate refuses a type that is configured in part: half a configuration would register a type
// whose tokens could not be checked, which is worse than not accepting that kind of caller. A type
// of several issuers needs two or more, each with its URL and its keys, beside the audience, and
// names no Issuer or Keys of its own, which would check a token against one issuer's keys alone.
func (t TokenType) Validate() error {
	if !t.Configured() {
		return nil
	}
	if len(t.Issuers) > 0 {
		if len(t.Issuers) < 2 || t.Issuer != "" || t.Keys != nil || t.Audience == "" {
			return fmt.Errorf("identity: the token type %s names %d issuers beside the issuer %q, keys %t and the audience %q; a type of several issuers names two or more of them and an audience, and no issuer or keys of its own", t.Name, len(t.Issuers), t.Issuer, t.Keys != nil, t.Audience)
		}
		for i, issuer := range t.Issuers {
			if issuer.URL == "" || issuer.Keys == nil {
				return fmt.Errorf("identity: the token type %s's issuer %d is configured in part (URL %q, keys %t); it needs both", t.Name, i+1, issuer.URL, issuer.Keys != nil)
			}
		}
		return nil
	}
	if t.Issuer == "" || t.Audience == "" || t.Keys == nil {
		return fmt.Errorf("identity: the token type %s is configured in part (issuer %q, audience %q, keys %t); it needs all three or none", t.Name, t.Issuer, t.Audience, t.Keys != nil)
	}
	return nil
}

// Trade is one exchange a provider decides: the subject token's type, the verified claims of the
// subject token and of the actor token (nil for none), the session name the request names, and
// the projects it asks for. Context is the request's, and Token the subject token as the request
// carried it, for a decision that asks another service about the token again: the kubernetes
// provider's of a person's pod, which has the pod's cluster review the token
// (podperson.Persons.PersonOfPod). A nil Context reads as context.Background.
type Trade struct {
	TokenType string
	Subject   map[string]any
	Actor     map[string]any
	Session   string
	Projects  []string
	Context   context.Context
	Token     string
}

// SubjectKind says which kind of identity a launcher credential's subject names. The zero value
// is a subject no provider claims: a Kubernetes token login's, which the broker holds to a
// setting of its own.
type SubjectKind string

const (
	// SubjectOther is every subject no provider wrote as a machine's or a sign-in's.
	SubjectOther SubjectKind = ""
	// SubjectMachine is a machine's own credential, which acts for no person.
	SubjectMachine SubjectKind = "machine"
	// SubjectSignIn is a person's sign-in on a machine, whose credential acts for that person.
	SubjectSignIn SubjectKind = "signin"
)

// Subject is a launcher credential's subject read back: its kind, the account it carries (the
// machine's, for a sign-in the box's) and that account's principal. Every field is empty for
// SubjectOther.
type Subject struct {
	Kind      SubjectKind
	Account   Account
	Principal string
}

// Subjects reads the subjects and spells the principals that enrollment and requests act on.
type Subjects interface {
	// ReadSubject answers SubjectOther for a subject no provider wrote, a malformed one included.
	ReadSubject(subject string) Subject
	// PodPrincipal is the pod provider's principal of a service account, "" without one.
	PodPrincipal(account string) string
}

// AccountClaims are a verified service-account token's subject, the pod it is bound to ("" for
// none), the name of the issuer that signed it (Caller.Issuer), its expiry, and when it was issued
// (zero for a token with no iat).
type AccountClaims struct {
	Subject, PodUID, Issuer string
	Pod                    PodIdentity
	Expiry, IssuedAt        time.Time
}

// PodClaims are a verified pod token's subject, the pod it is bound to, and the name of the issuer
// that signed it (Caller.Issuer).
type PodClaims struct {
	Subject, PodUID, Issuer string
}

// PodVerifier verifies projected service-account tokens, each against the issuer its iss names:
// Verify a pod's own token, bound to its pod, for enrollment and renewal; VerifyAccount a
// service's token, bound to a pod or to none, for its token login.
type PodVerifier interface {
	Verify(ctx context.Context, raw string) (PodClaims, error)
	VerifyAccount(ctx context.Context, raw string) (AccountClaims, error)
}

// Provider is one caller identity provider.
type Provider interface {
	Kind() Kind
	// TokenTypes is every type it registers, configured or not.
	TokenTypes() []TokenType
	// Listings are the identities its entries list, each spelled with its principal.
	Listings() []exchange.Listing
	// Decide answers the claims a trade of one of its subject types mints.
	Decide(trade Trade) (exchange.Claims, error)
	// Principal spells the principal of one of its accounts.
	Principal(address string) string
}

// LauncherProvider is a provider that mints a launcher credential for some of its token types
// (TokenType.Launcher is not LauncherNone). A provider whose trades mint none is not one, and the
// registry reads no subject from it.
type LauncherProvider interface {
	Provider
	// LauncherSubject is the subject and host of the launcher credential such a trade mints,
	// thumbprint being the key the trade's proof presented.
	LauncherSubject(trade Trade, claims exchange.Claims, thumbprint string) (subject, host string)
	// ReadSubject claims a launcher subject this provider wrote, and false for any other.
	ReadSubject(subject string) (Subject, bool)
}

// PodProvider is the provider whose tokens are pods' own: a pod enrolls and registers its session
// with them.
type PodProvider interface {
	Provider
	// PodVerifier verifies pod tokens of any audience audiences lists; nil on a provider with no
	// issuer and on an empty list, which no token could carry.
	PodVerifier(audiences []string) PodVerifier
	// Registration refuses what a pod-session registration must refuse before it is written.
	Registration(account, podUID, session string) error
	// IssuerNamed refuses a pod of account whose token the issuer at the URL issuer signed
	// wherever the pod's own trade refuses such a token for its issuer, so a registered-session
	// delegation holds a registration's recorded issuer to the account's current entry.
	IssuerNamed(account, issuer string) error
}

// Use names what a caller verifier authenticates callers of.
type Use int

const (
	// UseAPI is a caller of the broker's own API (BROKER_API_ACCOUNTS).
	UseAPI Use = iota
	// UseNATS is a service connecting to the hub through the NATS auth service.
	UseNATS
)

// Site is where the broker's settings met an account a provider must serve: the setting that names
// it, the entry's text where the provider's sentence quotes one ("" for a setting whose refusal
// names no entry).
type Site struct {
	Setting, Entry string
}

// Mention is one place a provider's own settings name an account or a service: the variable and
// the entry's text, the person it acts for ("" for none), the service it names, an account
// listed to read alone (ReadOnly) among them, and the job list a job entry gives it. A setting a
// provider does not own is checked against what the provider's settings say through these.
type Mention struct {
	Variable, Entry, Person, Service string
	ReadOnly                         bool
	// Job is the job list a job entry gives the account in place of a person; the zero
	// JobProjects for every other entry.
	Job exchange.JobProjects
}

// ErrAccountForm is what every refusal of an account written in no provider's form wraps: the
// registry's, for a setting that names a caller, and a provider's own, for a setting that names
// an account of its kind. A setting matches it (errors.Is) to refuse in its own words, naming
// its entry form.
var ErrAccountForm = errors.New("the account is written in no form this build of cipherd reads")

// FormError is a refusal of an account's form in the setting's own words, carrying ErrAccountForm
// for the readers that classify it (errors.Is) without printing the sentinel inside the sentence:
// what an operator greps for is the words their setting has always given them, and what the code
// branches on is the sentinel.
type FormError struct {
	// Words is the whole refusal, as the setting words it.
	Words string
}

func (e *FormError) Error() string { return e.Words }

// Unwrap answers ErrAccountForm, so errors.Is classifies this refusal without its text.
func (e *FormError) Unwrap() error { return ErrAccountForm }
