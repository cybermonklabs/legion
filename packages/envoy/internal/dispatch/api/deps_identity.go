package api

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

type IdentityDepsInput struct {
	OIDC core.ServiceTokenVerifier
	// BrokerTokens decides a broker-issued DPoP token; nil where no broker is configured. See
	// Deps.BrokerTokens; cmd/dispatch builds it (brokerTokenVerifier).
	BrokerTokens *ciphertoken.Verifier
	// AgentSecretsURL is the secrets broker's API base URL (DISPATCH_AGENT_SECRETS_URL); empty
	// means the feature is off. AgentSecretsTokenFile is the file holding Dispatch's own
	// projected Kubernetes ServiceAccount token, which the client presents on every broker call.
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	Standing              identity.StandingReader
	People                core.PeopleLocks
	BrokerTokenAdmitted   func(ctx context.Context)
}

func newIdentityDeps(input IdentityDepsInput) core.IdentityDeps {
	var agentSecretsClient *cipher.Client
	if url := strings.TrimSpace(input.AgentSecretsURL); url != "" {
		agentSecretsClient = cipher.New(url, input.AgentSecretsTokenFile)
	}
	return core.IdentityDeps{
		OIDC: input.OIDC, BrokerTokens: input.BrokerTokens, AgentSecrets: agentSecretsClient,
		Standing: input.Standing, People: input.People, BrokerTokenAdmitted: input.BrokerTokenAdmitted,
	}
}
