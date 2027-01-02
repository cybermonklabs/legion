package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
)

func brokerTokens(t *testing.T, broker *ciphertokentest.StubBroker, adjust ...func(*ciphertoken.Options)) *callers.Brokers {
	t.Helper()
	tokens := callers.NewBrokers(callers.BrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: "/var/run/secrets/broker/token", Origin: callerstest.Origin})
	callerstest.ServeTokens(t, tokens, broker.Server.URL, &callerstest.ProofsInMemory{}, adjust...)
	return tokens
}

func resultsAnswer(session, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Person:       "ada@example.com",
		ProjectScope: ciphertoken.ProjectScopeResults,
		Projects:     []string{"ACME"},
		Scope:        ciphertoken.ScopeResults,
		CI: &ciphertoken.CIRun{
			Repository: "example-org/example-repo", WorkflowRef: "example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/topic",
			Ref: "refs/heads/topic", SHA: "0123456789abcdef0123456789abcdef01234567", EventName: "push",
			RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
		},
		ValidFor:   new(int64(8)),
		ClientID:   ciphertoken.ExchangeClientID,
		Thumbprint: jkt,
	}
}
