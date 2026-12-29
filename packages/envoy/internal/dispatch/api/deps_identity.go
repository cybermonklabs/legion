package api

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

type PeopleLocks interface {
	LockForShare(ctx context.Context, tx pgx.Tx, email string) (auth.PersonMembership, error)
}

type identityDeps struct {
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
	Standing     identity.StandingReader
	People       PeopleLocks
	// BrokerTokenAdmitted is what a test process runs, with the request's context, when a request
	// presenting a broker token passes its last credential check (brokerTokenActor). nil, which
	// every deployment leaves it, runs nothing.
	BrokerTokenAdmitted func(ctx context.Context)
}

type IdentityDepsInput struct {
	OIDC ServiceTokenVerifier
	// BrokerTokens decides a broker-issued DPoP token; nil where no broker is configured. See
	// Deps.BrokerTokens; cmd/dispatch builds it (brokerTokenVerifier).
	BrokerTokens *ciphertoken.Verifier
	// AgentSecretsURL is the secrets broker's API base URL (DISPATCH_AGENT_SECRETS_URL); empty
	// means the feature is off. AgentSecretsTokenFile is the file holding Dispatch's own
	// projected Kubernetes ServiceAccount token, which the client presents on every broker call.
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	Standing              identity.StandingReader
	People                PeopleLocks
	// BrokerTokenAdmitted is for test processes only; see Deps.BrokerTokenAdmitted.
	BrokerTokenAdmitted func(ctx context.Context)
}

func newIdentityDeps(input IdentityDepsInput) identityDeps {
	var agentSecretsClient *cipher.Client
	if url := strings.TrimSpace(input.AgentSecretsURL); url != "" {
		agentSecretsClient = cipher.New(url, input.AgentSecretsTokenFile)
	}
	return identityDeps{
		OIDC: input.OIDC, BrokerTokens: input.BrokerTokens, AgentSecrets: agentSecretsClient,
		Standing: input.Standing, People: input.People, BrokerTokenAdmitted: input.BrokerTokenAdmitted,
	}
}
