package oidcissuer

import (
	"context"
	"crypto"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	issuerBootMessage     = "broker: oidc issuer"
	issuerReadableMessage = "broker: oidc issuer can be read again"
)

// issuerReads reads each issuer's discovery document and key set on one oidc.IssuerSet, lazily:
// a token's check, the boot or the background reads whichever comes first.
type issuerReads struct {
	set *oidc.IssuerSet
}

func newIssuerReads(issuers []Issuer, arm oidc.WaitArm) *issuerReads {
	named := make([]oidc.NamedIssuer, len(issuers))
	for i, issuer := range issuers {
		named[i] = oidc.NamedIssuer{Name: issuer.Name, URL: issuer.URL}
	}
	return &issuerReads{set: oidc.NewIssuerSet(named, oidc.DefaultKeysFailureSpacing, oidc.WithWaitArm(arm))}
}

// boot tries every issuer at once and logs whether each could be read. An issuer it cannot read
// refuses no boot: run reads it again in the background.
func (r *issuerReads) boot(ctx context.Context) {
	for _, read := range r.set.Boot(ctx) {
		slog.Info(issuerBootMessage, "name", read.Issuer.Name, "url", redact.URL(read.Issuer.URL), "read", read.Read)
	}
}

func (r *issuerReads) run(ctx context.Context) {
	r.set.Run(ctx, func(issuer oidc.NamedIssuer) {
		slog.Info(issuerReadableMessage, "name", issuer.Name, "url", redact.URL(issuer.URL))
	})
}

// keys is the key source of the issuer at url.
func (r *issuerReads) keys(url string) identity.KeySource { return issuerKeys{set: r.set, url: url} }

type issuerKeys struct {
	set *oidc.IssuerSet
	url string
}

func (k issuerKeys) Key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	return k.set.Key(ctx, k.url, kid, alg)
}

// instanceVerifier verifies a registration's token, raw, with the shared internal/oidc verifier of
// the issuer whose URL its iss equals exactly: the signature against that issuer's published keys,
// the iss, the issuer's own audience, exp and nbf. It reads the account and the instance from the
// claims that verification's signature covers (oidc.Verifier.VerifyClaims), never from the token's
// text.
type instanceVerifier struct {
	issuers []issuerVerifier
	front   rolefront.Front
}

type issuerVerifier struct {
	issuer   Issuer
	verifier *oidc.Verifier
}

var _ identity.InstanceVerifier = instanceVerifier{}

func (v instanceVerifier) TakesIssuer(iss string) bool {
	_, ok := v.of(iss)
	return ok
}

func (v instanceVerifier) of(iss string) (issuerVerifier, bool) {
	for _, entry := range v.issuers {
		if entry.issuer.URL == iss {
			return entry, true
		}
	}
	return issuerVerifier{}, false
}

// VerifyAccount verifies raw and answers its account, oidc:<issuer name>:<account claim value>,
// as Subject, its instance as PodUID ("" for a token whose instance claim names none), and the
// issuer's name as Issuer. Every error wraps an oidc sentinel: oidc.ErrIssuer for a token of no
// listed issuer, oidc.ErrExpired for an expired one, and oidc.ErrMalformed for one whose account
// claim names no account.
func (v instanceVerifier) VerifyAccount(ctx context.Context, raw string) (identity.AccountClaims, error) {
	iss, err := oidc.UnverifiedIssuer(raw)
	if err != nil {
		return identity.AccountClaims{}, fmt.Errorf("%w: %v", oidc.ErrMalformed, err)
	}
	entry, ok := v.of(iss)
	if !ok {
		return identity.AccountClaims{}, fmt.Errorf("%w: its iss names no issuer of %s", oidc.ErrIssuer, IssuersSetting)
	}
	var claims map[string]any
	verified, err := entry.verifier.VerifyClaims(ctx, raw, &claims)
	if err != nil {
		return identity.AccountClaims{}, err
	}
	account, instance, ok := entry.issuer.read(claims)
	if !ok {
		return identity.AccountClaims{}, fmt.Errorf("%w: the token's claim %s names no account of the issuer %s", oidc.ErrMalformed, entry.issuer.Account, entry.issuer.Name)
	}
	if err := refuseWorkloadPrincipal(v.front, entry.issuer, account, claims); err != nil {
		return identity.AccountClaims{}, err
	}
	var issuedAt time.Time
	if iat, ok := claims["iat"].(float64); ok {
		issuedAt = time.Unix(int64(iat), 0)
	}
	return identity.AccountClaims{Subject: account, PodUID: instance, Issuer: entry.issuer.Name, Expiry: verified.Expiry, IssuedAt: issuedAt}, nil
}

// Verify verifies raw as VerifyAccount does and refuses a token that names no instance, wrapping
// exchange.ErrNoPodBinding: such a token proves only that its account exists.
func (v instanceVerifier) Verify(ctx context.Context, raw string) (identity.PodClaims, error) {
	claims, err := v.VerifyAccount(ctx, raw)
	if err != nil {
		return identity.PodClaims{}, err
	}
	if claims.PodUID == "" {
		return identity.PodClaims{}, noInstance(claims.Subject)
	}
	return identity.PodClaims{Subject: claims.Subject, PodUID: claims.PodUID, Issuer: claims.Issuer}, nil
}

func noInstance(account string) error {
	return fmt.Errorf("%w: %s presented a token that names no instance, which proves only that the account exists", exchange.ErrNoPodBinding, account)
}

// read is the account, oidc:<name>:<account claim value>, and the instance a token of the issuer
// names in its verified claims, and false where the account claim names no account. The instance
// is "" where its claim names none, which the provider's rules refuse.
func (i Issuer) read(claims map[string]any) (account, instance string, ok bool) {
	value, ok := i.Account.Resolve(claims)
	if !ok {
		return "", "", false
	}
	instance, _ = i.Instance.Resolve(claims)
	return AccountPrefix + i.Name + ":" + value, instance, true
}
