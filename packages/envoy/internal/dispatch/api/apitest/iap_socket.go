//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const IapSocketAudience = "/projects/123456789012/global/backendServices/9876543210"

type IapSocketKeys struct {
	keys     *oidctest.Issuer
	Signing  *oidctest.Key
	Identity identity.IAPIdentity
	Clock    clock.Clock
}

func NewIAPSocketKeys(t *testing.T, database *store.Store, judged clock.Clock) IapSocketKeys {
	t.Helper()
	keys := oidctest.New(t)
	signing := oidctest.NewES256Key(t, "iap-key")
	keys.Publish(signing)
	return IapSocketKeys{keys: keys, Signing: signing, Clock: judged, Identity: identity.IAPIdentity{
		Verifier: oidc.NewIAPVerifierOn(IapSocketAudience, oidc.NewKeysAt(keys.URL()+"/keys", oidc.WithWaitArm(testwait.BoundArm(t))), judged),
		Rule:     identity.DomainRule{Domain: "example.com"},
		People:   peoplestore.NewPgPeopleStore(database.Pool, TestSigningKey, nil),
	}}
}

func (k IapSocketKeys) Assertion(t *testing.T, exp time.Time) http.Header {
	t.Helper()
	header := http.Header{}
	header.Set(identity.IAPAssertionHeader, k.keys.Mint(t, k.Signing, map[string]any{
		"iss": oidc.IAPIssuer, "aud": IapSocketAudience, "sub": "accounts.google.com:118000000000000000001",
		"email": "a.person@example.com", "hd": "example.com",
		"iat": k.Clock.Now().Add(-10 * time.Minute).Unix(), "exp": exp.Unix(),
	}))
	return header
}

func (k IapSocketKeys) Expiring(t *testing.T, lifetime time.Duration) http.Header {
	t.Helper()
	exp := k.Clock.Now().Add(-oidc.IAPClockSkew + lifetime).Truncate(time.Second).Add(time.Second)
	return k.Assertion(t, exp)
}

func (k IapSocketKeys) PastExpiry(t *testing.T, header http.Header) time.Time {
	t.Helper()
	claims, err := k.Identity.Verifier.Verify(testwait.Context(t), header.Get(identity.IAPAssertionHeader))
	if err != nil {
		t.Fatalf("the verifier refused the assertion whose expiry the row reads: %v", err)
	}
	return claims.Expiry.Add(oidc.IAPClockSkew + time.Second)
}
