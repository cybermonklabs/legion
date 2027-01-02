package identitytest

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type TradeFixture struct {
	TokenType     string
	Claims, Actor map[string]any
	WantPrincipal string
}

type Fixture struct {
	New            func(t *testing.T, issuer string, keys *oidc.Keys, audience string) identity.Provider
	Kind           identity.Kind
	Audience       string
	Subject        string
	Claims         map[string]any
	CallerLifetime time.Duration
	Want           identity.Account
	Trades         []TradeFixture
}

type callerProvider interface {
	CallerVerifier(audiences []string) identity.CallerVerifier
}

const contractSession = "contract-session"

func Contract(t *testing.T, f Fixture) {
	t.Helper()
	ctx := context.Background()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "contract-key")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("identitytest: read the issuer's keys: %v", err)
	}
	p := f.New(t, issuer.URL(), keys, f.Audience)
	if registers := len(p.TokenTypes()) > 0; registers != (len(f.Trades) > 0) {
		t.Fatalf("identitytest: the provider registers a token type = %v and the fixture lists a trade = %v; the contract holds what a provider decides on each type it registers", registers, len(f.Trades) > 0)
	}
	token := func(claims map[string]any) string {
		merged := maps.Clone(claims)
		maps.Copy(merged, f.Claims)
		return issuer.Mint(t, key, merged)
	}
	callerClaims := func(i *oidctest.Issuer, audience string) map[string]any {
		claims := i.Claims(f.Subject, audience)
		if f.CallerLifetime > 0 {
			issuedAt := time.Unix(claims["iat"].(int64), 0)
			claims["exp"] = issuedAt.Add(f.CallerLifetime).Unix()
		}
		return claims
	}
	callers, verifiesCallers := p.(callerProvider)
	if wanted := f.Want != (identity.Account{}); verifiesCallers != wanted {
		t.Fatalf("identitytest: the provider has a CallerVerifier = %v and the fixture names an account to verify to = %v; a provider that verifies the broker's own callers names one, and a provider that verifies none names none", verifiesCallers, wanted)
	}
	verify := func(raw string) (identity.Caller, error) {
		return callers.CallerVerifier([]string{f.Audience}).VerifyCaller(ctx, raw)
	}

	t.Run("its kind", func(t *testing.T) {
		if p.Kind() != f.Kind {
			t.Errorf("Kind() = %q, want %q", p.Kind(), f.Kind)
		}
		if verifiesCallers && f.Want.Kind != f.Kind {
			t.Errorf("the fixture verifies to an account of kind %q, want its own kind %q", f.Want.Kind, f.Kind)
		}
	})
	if !verifiesCallers {
		contractTypesAndTrades(t, p, f, issuer.URL())
		return
	}
	t.Run("a valid token verifies to its account and subject", func(t *testing.T) {
		caller, err := verify(token(callerClaims(issuer, f.Audience)))
		if err != nil {
			t.Fatalf("VerifyCaller(a valid token) = %v", err)
		}
		if caller.Account != f.Want || caller.Subject != f.Subject || caller.Expiry.IsZero() {
			t.Errorf("VerifyCaller(a valid token) = %+v, want account %+v, subject %q and an expiry", caller, f.Want, f.Subject)
		}
	})
	t.Run("a token for another audience is refused", func(t *testing.T) {
		claims := callerClaims(issuer, "https://elsewhere.example")
		if _, err := verify(token(claims)); !errors.Is(err, oidc.ErrAudience) {
			t.Errorf("VerifyCaller(another audience's token) = %v, want oidc.ErrAudience", err)
		}
	})
	t.Run("a token of another issuer is refused", func(t *testing.T) {
		other := oidctest.New(t)
		otherKey := other.PublishKey(t, "contract-key")
		merged := callerClaims(other, f.Audience)
		maps.Copy(merged, f.Claims)
		if _, err := verify(other.Mint(t, otherKey, merged)); !errors.Is(err, oidc.ErrIssuer) {
			t.Errorf("VerifyCaller(another issuer's token) = %v, want oidc.ErrIssuer", err)
		}
	})
	t.Run("a token past its expiry is refused", func(t *testing.T) {
		claims := issuer.Claims(f.Subject, f.Audience)
		claims["iat"], claims["exp"] = time.Now().Add(-2*time.Hour).Unix(), time.Now().Add(-time.Hour).Unix()
		if _, err := verify(token(claims)); !errors.Is(err, oidc.ErrExpired) {
			t.Errorf("VerifyCaller(an expired token) = %v, want oidc.ErrExpired", err)
		}
	})
	contractTypesAndTrades(t, p, f, issuer.URL())
}

func contractTypesAndTrades(t *testing.T, p identity.Provider, f Fixture, issuer string) {
	t.Helper()
	if len(f.Trades) == 0 {
		t.Run("a provider of no token type trades nothing", func(t *testing.T) {
			if claims, err := p.Decide(identity.Trade{Session: contractSession}); err == nil || len(p.Listings()) != 0 {
				t.Errorf("Decide = %+v, %v and Listings = %v, want a refusal and none", claims, err, p.Listings())
			}
		})
		return
	}
	t.Run("each subject type names the configured issuer and audience", func(t *testing.T) {
		var subjects int
		for _, tt := range p.TokenTypes() {
			if tt.ActorOnly || !tt.Configured() {
				continue
			}
			subjects++
			if tt.Issuer != issuer || tt.Audience != f.Audience {
				t.Errorf("token type %s names issuer %q and audience %q, want %q and %q", tt.Name, tt.Issuer, tt.Audience, issuer, f.Audience)
			}
		}
		if subjects == 0 {
			t.Error("the provider configured no subject type for its issuer and audience")
		}
	})
	t.Run("each trade decides its principal", func(t *testing.T) {
		for _, trade := range f.Trades {
			claims, err := p.Decide(identity.Trade{TokenType: trade.TokenType, Subject: trade.Claims, Actor: trade.Actor, Session: contractSession})
			if err != nil {
				t.Errorf("Decide(%s) = %v", trade.TokenType, err)
				continue
			}
			if claims.Principal != trade.WantPrincipal {
				t.Errorf("Decide(%s).Principal = %q, want %q", trade.TokenType, claims.Principal, trade.WantPrincipal)
			}
		}
	})
}
