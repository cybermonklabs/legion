package identity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type Kind string

type Account struct {
	Kind    Kind
	Address string
}

// Caller is the account behind a verified platform token. Pod is the uid of the pod that the token is
// bound to, "" for a token bound to none.
type Caller struct {
	Account  Account
	Subject  string
	Pod      string
	Issuer   string
	IssuedAt time.Time
	Expiry   time.Time
}

type CallerVerifier interface {
	Kind() Kind
	TakesIssuer(iss string) bool
	VerifyCaller(ctx context.Context, raw string) (Caller, error)
}

type NoAccountError struct{ Reason, Brief string }

func (e *NoAccountError) Error() string { return e.Reason }

type KeySource = oidc.KeySource

type Launcher int

const (
	LauncherNone Launcher = iota
	LauncherMachine
	LauncherSignIn
)

type TokenType struct {
	Name, Issuer, Audience string
	Keys                   KeySource
	Issuers                []TypeIssuer
	SingleUse              bool
	Tolerance              time.Duration
	ActorOnly              bool
	Actor                  string
	Launcher               Launcher
}

type TypeIssuer struct {
	URL  string
	Keys KeySource
}

func (t TokenType) Configured() bool {
	return t.Issuer != "" || len(t.Issuers) > 0 || t.Audience != "" || t.Keys != nil
}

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

type Trade struct {
	TokenType string
	Subject   map[string]any
	Actor     map[string]any
	Session   string
	Projects  []string
	Context   context.Context
	Token     string
}

type SubjectKind string

const (
	SubjectOther   SubjectKind = ""
	SubjectMachine SubjectKind = "machine"
	SubjectSignIn  SubjectKind = "signin"
)

type Subject struct {
	Kind      SubjectKind
	Account   Account
	Principal string
}

type Subjects interface {
	ReadSubject(subject string) Subject
	CloudProject(subject, host string) string
	PodPrincipal(account string) string
}

type AccountClaims struct {
	Subject, PodUID, Issuer string
	Expiry, IssuedAt        time.Time
}

type PodClaims struct {
	Subject, PodUID, Issuer string
}

type PodVerifier interface {
	Verify(ctx context.Context, raw string) (PodClaims, error)
	VerifyAccount(ctx context.Context, raw string) (AccountClaims, error)
}

type Provider interface {
	Kind() Kind
	TokenTypes() []TokenType
	Listings() []exchange.Listing
	Decide(trade Trade) (exchange.Claims, error)
	Principal(address string) string
}

type LauncherProvider interface {
	Provider
	LauncherSubject(trade Trade, claims exchange.Claims, thumbprint string) (subject, host string)
	ReadSubject(subject string) (Subject, bool)
}

type PodProvider interface {
	Provider
	PodVerifier(audiences []string) PodVerifier
	Registration(account, podUID, session string) error
	IssuerNamed(account, issuer string) error
}

type Use int

const (
	UseAPI Use = iota
	UseNATS
)

type Site struct {
	Setting, Entry string
	Edge           bool
}

type Mention struct {
	Variable, Entry, Person, Service string
	ReadOnly                         bool
	Job                              exchange.JobProjects
}

var ErrAccountForm = errors.New("the account is written in no form this build of cipherd reads")

type FormError struct {
	Words string
}

func (e *FormError) Error() string { return e.Words }

func (e *FormError) Unwrap() error { return ErrAccountForm }
