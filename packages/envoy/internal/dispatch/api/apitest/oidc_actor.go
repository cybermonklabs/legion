//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	ServiceTokenAudience = "dispatch"
	ServiceTokenSubject  = "system:serviceaccount:legion:legion-worker"
)

type ServiceTokenIssuer struct {
	*oidctest.Issuer
	Signing *oidctest.Key
}

func NewServiceTokenIssuer(t *testing.T) *ServiceTokenIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	return &ServiceTokenIssuer{Issuer: issuer, Signing: issuer.PublishKey(t, "service-token-key")}
}

func (ti *ServiceTokenIssuer) MintMethod(t *testing.T, audience string) string {
	t.Helper()
	return ti.Mint(t, ti.Signing, ti.Claims(ServiceTokenSubject, audience))
}

func (ti *ServiceTokenIssuer) Verifier(t *testing.T) *oidc.VerifierSet {
	t.Helper()
	return ServiceVerifierAt(t, ti.URL())
}

func ServiceVerifierAt(t *testing.T, issuer string) *oidc.VerifierSet {
	t.Helper()
	return oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer}}, ServiceTokenAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
}

func (ti *ServiceTokenIssuer) DiscoveredVerifier(t *testing.T) *oidc.VerifierSet {
	t.Helper()
	verifier := ti.Verifier(t)
	if err := verifier.Discover(t.Context()); err != nil {
		t.Fatalf("discover the service-token issuer: %v", err)
	}
	return verifier
}
