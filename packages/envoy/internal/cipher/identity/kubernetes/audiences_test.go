package kubernetes_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/idtoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

// audienceRig is a cluster issuer, its signing key and a provider listing workerAccount, for the
// tests of what audiences a verifier takes.
type audienceRig struct {
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	provider *kubernetes.Provider
}

func audiences(t *testing.T) audienceRig {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "cluster-key")
	keys, err := idtoken.NewKeys(context.Background(), issuer.URL())
	if err != nil {
		t.Fatalf("idtoken.NewKeys: %v", err)
	}
	p, err := kubernetes.New(kubernetes.Config{
		Issuer: issuer.URL(), Keys: keys,
		Accounts: []kubernetes.AccountEntry{{Account: workerAccount, Project: project, Person: person}},
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return audienceRig{issuer: issuer, key: key, provider: p}
}

// podToken is a pod's projected token of audience, bound to podUID.
func (r audienceRig) podToken(t *testing.T, audience string) string {
	t.Helper()
	claims := maps.Clone(r.issuer.Claims(workerAccount, audience))
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return r.issuer.Mint(t, r.key, claims)
}

// TestAPodTokenOfEveryListedAudienceVerifies holds the provider to what BROKER_K8S_OIDC_AUDIENCE
// means: the setting lists one or more audiences of the one cluster issuer, a pod presents a
// token of any of them, and a token of an audience the list does not hold is refused for its
// audience. A deployment renaming its audience lists both while its pods roll.
func TestAPodTokenOfEveryListedAudienceVerifies(t *testing.T) {
	ctx := context.Background()
	rig := audiences(t)
	listed := []string{"broker-new", "broker-old"}
	verifier := rig.provider.PodVerifier(listed)
	for _, audience := range listed {
		claims, err := verifier.Verify(ctx, rig.podToken(t, audience))
		if err != nil {
			t.Fatalf("Verify(a pod token of the listed audience %q) = %v", audience, err)
		}
		if claims.Subject != workerAccount || claims.PodUID != podUID {
			t.Errorf("Verify(a pod token of %q) = %+v, want the account and its pod", audience, claims)
		}
	}
	if _, err := verifier.Verify(ctx, rig.podToken(t, "broker-other")); !errors.Is(err, idtoken.ErrAudience) {
		t.Errorf("Verify(a pod token of an unlisted audience) = %v, want idtoken.ErrAudience", err)
	}
}

// TestACallersTokenOfEveryListedAudienceVerifies is the same list at the API's and the NATS auth
// service's callers, which read the same setting's audiences.
func TestACallersTokenOfEveryListedAudienceVerifies(t *testing.T) {
	ctx := context.Background()
	rig := audiences(t)
	listed := []string{"broker-new", "broker-old"}
	verifier := rig.provider.CallerVerifier(listed)
	for _, audience := range listed {
		caller, err := verifier.VerifyCaller(ctx, rig.podToken(t, audience))
		if err != nil {
			t.Fatalf("VerifyCaller(a token of the listed audience %q) = %v", audience, err)
		}
		if caller.Account.Address != workerAccount {
			t.Errorf("VerifyCaller(a token of %q) = %+v, want the account", audience, caller.Account)
		}
	}
	if _, err := verifier.VerifyCaller(ctx, rig.podToken(t, "broker-other")); !errors.Is(err, idtoken.ErrAudience) {
		t.Errorf("VerifyCaller(a token of an unlisted audience) = %v, want idtoken.ErrAudience", err)
	}
}

// TestAProviderToldNoAudienceVerifiesNothing: an empty list is no audience to verify at, so each
// verifier is nil rather than one that takes a token of the empty audience.
func TestAProviderToldNoAudienceVerifiesNothing(t *testing.T) {
	rig := audiences(t)
	if verifier := rig.provider.PodVerifier(nil); verifier != nil {
		t.Errorf("PodVerifier(no audience) = %#v, want nil", verifier)
	}
	if verifier := rig.provider.CallerVerifier(nil); verifier != nil {
		t.Errorf("CallerVerifier(no audience) = %#v, want nil", verifier)
	}
}
