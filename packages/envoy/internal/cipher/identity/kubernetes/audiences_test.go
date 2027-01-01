package kubernetes_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type audienceRig struct {
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	provider *kubernetes.Provider
}

func audiences(t *testing.T) audienceRig {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "cluster-key")
	p, err := kubernetes.New(kubernetes.Config{
		Issuers:  []oidc.NamedIssuer{{URL: issuer.URL()}},
		Accounts: []kubernetes.AccountEntry{{Account: workerAccount, Project: project, Person: person}},
		WaitArm:  testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return audienceRig{issuer: issuer, key: key, provider: p}
}

func (r audienceRig) podToken(t *testing.T, audience string) string {
	t.Helper()
	claims := maps.Clone(r.issuer.Claims(workerAccount, audience))
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return r.issuer.Mint(t, r.key, claims)
}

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
	if _, err := verifier.Verify(ctx, rig.podToken(t, "broker-other")); !errors.Is(err, oidc.ErrAudience) {
		t.Errorf("Verify(a pod token of an unlisted audience) = %v, want oidc.ErrAudience", err)
	}
}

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
		if caller.Pod != podUID {
			t.Errorf("VerifyCaller(a token of %q) names the pod %q, want %q, which its token is bound to", audience, caller.Pod, podUID)
		}
	}
	unbound, err := verifier.VerifyCaller(ctx, rig.issuer.Mint(t, rig.key, rig.issuer.Claims(workerAccount, "broker-new")))
	if err != nil || unbound.Pod != "" {
		t.Errorf("VerifyCaller(a token bound to no pod) = %+v, %v, want its account and no pod", unbound, err)
	}
	if _, err := verifier.VerifyCaller(ctx, rig.podToken(t, "broker-other")); !errors.Is(err, oidc.ErrAudience) {
		t.Errorf("VerifyCaller(a token of an unlisted audience) = %v, want oidc.ErrAudience", err)
	}
}

func TestAProviderToldNoAudienceVerifiesNothing(t *testing.T) {
	rig := audiences(t)
	if verifier := rig.provider.PodVerifier(nil); verifier != nil {
		t.Errorf("PodVerifier(no audience) = %#v, want nil", verifier)
	}
	if verifier := rig.provider.CallerVerifier(nil); verifier != nil {
		t.Errorf("CallerVerifier(no audience) = %#v, want nil", verifier)
	}
}
