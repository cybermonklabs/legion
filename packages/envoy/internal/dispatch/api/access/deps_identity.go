package access

import (
	"strings"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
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
	// HostedCI admits a hosted job's GitHub Actions OIDC token on the hosted CI routes; see
	// Deps.HostedCI. cmd/dispatch builds it from the DISPATCH_HOSTED_CI_* settings.
	HostedCI *hostedci.Admission
}

func NewIdentityDeps(input IdentityDepsInput) core.IdentityDeps {
	var agentSecretsClient *ciphercontrol.Approver
	if url := strings.TrimSpace(input.AgentSecretsURL); url != "" {
		agentSecretsClient = cipher.New(url, input.AgentSecretsTokenFile)
	}
	return core.IdentityDeps{OIDC: input.OIDC, BrokerTokens: input.BrokerTokens, AgentSecrets: agentSecretsClient, HostedCI: input.HostedCI}
}
