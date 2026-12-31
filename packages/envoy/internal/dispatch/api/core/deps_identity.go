package core

import (
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
)

type IdentityDeps struct {
	// OIDC verifies a JWT-shaped bearer as a Kubernetes pod's projected
	// service-account token; nil is the unconfigured deployment, where a
	// JWT-shaped bearer is only ever an unknown personal token. A configured
	// verifier stays non-nil while its issuer is undiscovered, so such a bearer
	// is answered 503 then, never taken for a personal token.
	OIDC ServiceTokenVerifier
	// BrokerTokens decides a caller presenting an access token the secrets broker issued, under
	// the DPoP scheme (brokerTokenActor); nil is a deployment with no broker, which has no such
	// credential kind and answers a DPoP presentation exactly as it always has.
	BrokerTokens *ciphertoken.Verifier
	// AgentSecrets relays the credential-request UI to the secrets broker; nil (the broker URL
	// is unconfigured) means the feature is off: the pending list answers null, and every other
	// handler that needs it answers 404 FEATURE_OFF.
	AgentSecrets *cipher.Client
	// HostedCI admits the GitHub Actions OIDC token of a hosted job on the hosted CI routes
	// (callerHostedCI), and no credential on any other route; nil, or an admission with no grant or
	// no verifier, is the unconfigured deployment, whose hosted CI routes refuse every token 403
	// HOSTED_CI_CALLER_REFUSED naming the rule configured.
	HostedCI *hostedci.Admission
}
