package kubernetes_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolefront"
)

const routingAudience = "example-broker-pod"

func twoClusterProvider(t *testing.T) (p *kubernetes.Provider, first, second *oidctest.Issuer, firstKey, secondKey *oidctest.Key) {
	t.Helper()
	first, second = oidctest.New(t), oidctest.New(t)
	firstKey, secondKey = first.PublishKey(t, "signing-key"), second.PublishKey(t, "signing-key")
	var err error
	p, err = kubernetes.New(kubernetes.Config{
		Issuers: []oidc.NamedIssuer{{Name: "first", URL: first.URL()}, {Name: "second", URL: second.URL()}},
		WaitArm: testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return p, first, second, firstKey, secondKey
}

func issuerReadsCount(issuer *oidctest.Issuer) [2]int {
	return [2]int{issuer.DiscoveryRequests(), issuer.JWKSFetches()}
}

func TestIssuerVerifiersRouteEachTokenByItsIssuer(t *testing.T) {
	ctx := context.Background()
	p, first, second, firstKey, secondKey := twoClusterProvider(t)
	verifier := p.PodVerifier([]string{routingAudience, "second-audience"})

	t.Run("each issuer's token verifies against its own issuer alone", func(t *testing.T) {
		claims, err := verifier.VerifyAccount(ctx, first.Mint(t, firstKey, first.Claims(workerAccount, routingAudience)))
		if err != nil || claims.Subject != workerAccount || claims.Issuer != "first" {
			t.Fatalf("VerifyAccount(first) = %+v, %v; want %s from first", claims, err, workerAccount)
		}
		if got := issuerReadsCount(second); got != [2]int{} {
			t.Fatalf("the first issuer's token read the second issuer %v times, want none", got)
		}

		claims, err = verifier.VerifyAccount(ctx, second.Mint(t, secondKey, second.Claims(workerAccount, "second-audience")))
		if err != nil || claims.Subject != workerAccount || claims.Issuer != "second" {
			t.Fatalf("VerifyAccount(second, second-audience) = %+v, %v; want %s from second", claims, err, workerAccount)
		}

		before := issuerReadsCount(second)
		if _, err := verifier.VerifyAccount(ctx, second.Mint(t, secondKey, first.Claims(workerAccount, routingAudience))); !errors.Is(err, oidc.ErrSignature) {
			t.Fatalf("VerifyAccount(first's iss signed by second) = %v, want ErrSignature", err)
		}
		if got := issuerReadsCount(second); got != before {
			t.Fatalf("a token naming the first issuer read the second: reads went from %v to %v", before, got)
		}

		if _, err := verifier.VerifyAccount(ctx, first.Mint(t, firstKey, first.Claims(workerAccount, "another-audience"))); !errors.Is(err, oidc.ErrAudience) {
			t.Fatalf("VerifyAccount(another audience) = %v, want ErrAudience", err)
		}
	})

	t.Run("a token carrying white space routes to its issuer and verifies", func(t *testing.T) {
		p, first, second, _, secondKey := twoClusterProvider(t)
		verifier := p.PodVerifier([]string{routingAudience})
		compact := second.Mint(t, secondKey, second.Claims(workerAccount, routingAudience))
		whiteSpaced := map[string]string{
			"trailing line feed": compact + "\n",
			"leading space":      " " + compact,
			"inner space":        compact[:10] + " " + compact[10:],
		}
		for name, raw := range whiteSpaced {
			claims, err := verifier.VerifyAccount(ctx, raw)
			if err != nil || claims.Subject != workerAccount || claims.Issuer != "second" {
				t.Errorf("%s: claims %+v, err %v; want %s from second", name, claims, err, workerAccount)
			}
		}
		if got := issuerReadsCount(first); got != [2]int{} {
			t.Fatalf("the second issuer's white-spaced tokens read the first issuer %v times, want none", got)
		}
	})

	t.Run("an issuer the provider does not name is ErrIssuer and reads nothing", func(t *testing.T) {
		p, first, second, _, _ := twoClusterProvider(t)
		third := oidctest.New(t)
		thirdKey := third.PublishKey(t, "signing-key")
		verifier := p.PodVerifier([]string{routingAudience})
		if _, err := verifier.VerifyAccount(ctx, third.Mint(t, thirdKey, third.Claims(workerAccount, routingAudience))); !errors.Is(err, oidc.ErrIssuer) {
			t.Fatalf("VerifyAccount(unnamed issuer) = %v, want ErrIssuer", err)
		}
		for name, issuer := range map[string]*oidctest.Issuer{"first": first, "second": second, "third": third} {
			if got := issuerReadsCount(issuer); got != [2]int{} {
				t.Errorf("the %s issuer was read %v times for an unnamed issuer's token, want none", name, got)
			}
		}
	})

	t.Run("a malformed token is ErrMalformed and reads nothing", func(t *testing.T) {
		p, first, second, _, _ := twoClusterProvider(t)
		verifier := p.PodVerifier([]string{routingAudience})
		for name, raw := range map[string]string{
			"not a JWT":               "not-a-token",
			"a payload not base64url": "e30.!!!.c2ln",
			"a payload not JSON":      "e30.bm90IGpzb24.c2ln",
		} {
			if _, err := verifier.VerifyAccount(ctx, raw); !errors.Is(err, oidc.ErrMalformed) {
				t.Errorf("%s (%q) = %v, want ErrMalformed", name, raw, err)
			}
		}
		if got := [2][2]int{issuerReadsCount(first), issuerReadsCount(second)}; got != [2][2]int{} {
			t.Fatalf("malformed tokens read the issuers %v times, want none", got)
		}
	})

	t.Run("an issuer that cannot be read is ErrIssuerUnavailable while the other still verifies", func(t *testing.T) {
		p, first, second, firstKey, secondKey := twoClusterProvider(t)
		first.FailDiscovery(http.StatusServiceUnavailable)
		verifier := p.PodVerifier([]string{routingAudience})
		if _, err := verifier.VerifyAccount(ctx, first.Mint(t, firstKey, first.Claims(workerAccount, routingAudience))); !errors.Is(err, oidc.ErrIssuerUnavailable) {
			t.Fatalf("VerifyAccount(unreadable issuer) = %v, want ErrIssuerUnavailable", err)
		}
		if claims, err := verifier.VerifyAccount(ctx, second.Mint(t, secondKey, second.Claims(workerAccount, routingAudience))); err != nil || claims.Issuer != "second" {
			t.Fatalf("VerifyAccount(the other issuer) = %+v, %v; want second", claims, err)
		}
	})
}

func TestUnderAnEnforcingFrontAProjectedTokenWithNoSubjectNamesNoAccount(t *testing.T) {
	ctx := context.Background()
	front, err := rolefront.Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "signing-key")
	provider := func(front rolefront.Front) *kubernetes.Provider {
		t.Helper()
		p, err := kubernetes.New(kubernetes.Config{
			Issuers: []oidc.NamedIssuer{{Name: "first", URL: issuer.URL()}}, WaitArm: testwait.BoundArm(t), RoleFront: front,
		})
		if err != nil {
			t.Fatalf("kubernetes.New: %v", err)
		}
		return p
	}
	claims := issuer.Claims(workerAccount, routingAudience)
	delete(claims, "sub")
	nameless := issuer.Mint(t, key, claims)
	enforced := provider(front)
	if _, err := enforced.PodVerifier([]string{routingAudience}).VerifyAccount(ctx, nameless); !errors.Is(err, identity.ErrNoSubject) || !errors.Is(err, oidc.ErrMalformed) {
		t.Errorf("VerifyAccount(a token with no sub), the front enforcing = %v, want %v and %v", err, identity.ErrNoSubject, oidc.ErrMalformed)
	}
	if _, err := enforced.CallerVerifier([]string{routingAudience}).VerifyCaller(ctx, nameless); !errors.Is(err, identity.ErrNoSubject) {
		t.Errorf("VerifyCaller(a token with no sub), the front enforcing = %v, want %v", err, identity.ErrNoSubject)
	}
	if got, err := enforced.PodVerifier([]string{routingAudience}).VerifyAccount(ctx, issuer.Mint(t, key, issuer.Claims(workerAccount, routingAudience))); err != nil || got.Subject != workerAccount {
		t.Errorf("VerifyAccount(a token with its sub), the front enforcing = %+v, %v; want %s", got, err, workerAccount)
	}
	if _, err := provider(rolefront.Front{}).PodVerifier([]string{routingAudience}).VerifyAccount(ctx, nameless); err != nil {
		t.Errorf("VerifyAccount(a token with no sub), the front off = %v, want the empty account as today", err)
	}
}
