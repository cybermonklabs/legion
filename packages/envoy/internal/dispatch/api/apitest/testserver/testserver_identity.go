//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/serviceend"
)

type IdentityTestOptions struct {
	Oidc            core.ServiceTokenVerifier
	ServiceEnds     *serviceend.Checker
	BrokerTokens    func(*store.Store) *ciphertoken.Verifier
	AgentSecretsURL string
}

func identityTestBrokerTokens(options IdentityTestOptions, database *store.Store) *ciphertoken.Verifier {
	if options.BrokerTokens == nil {
		return nil
	}
	return options.BrokerTokens(database)
}

func identityTestInput(t testing.TB, options IdentityTestOptions, brokerTokens *ciphertoken.Verifier) access.IdentityDepsInput {
	agentSecretsTokenFile := ""
	if options.AgentSecretsURL != "" {
		agentSecretsTokenFile = apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken)
	}
	return access.IdentityDepsInput{
		OIDC:                  options.Oidc,
		ServiceEnds:           options.ServiceEnds,
		BrokerTokens:          brokerTokens,
		AgentSecretsURL:       options.AgentSecretsURL,
		AgentSecretsTokenFile: agentSecretsTokenFile,
	}
}
