package main

import (
	"testing"

	"authelia.com/provider/oauth2/handler/rfc9449"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func listenerBrokerTokens(t *testing.T, broker *ciphertokentest.StubBroker) *callers.Brokers {
	t.Helper()
	return listenerBrokerTokensOver(t, broker.Server.URL, &callerstest.ProofsInMemory{})
}

func listenerBrokerTokensOver(t *testing.T, brokerURL string, replay rfc9449.DPoPReplayStorage, adjust ...func(*ciphertoken.Options)) *callers.Brokers {
	t.Helper()
	tokens := callers.NewBrokers(callers.BrokerConfig{
		BrokerURL:        brokerURL,
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           callerstest.Origin,
	})
	options := ciphertoken.Options{
		BrokerURL: brokerURL,
		Account:   callerstest.Account("listener-account-token"),
		Origins:   []string{callerstest.Origin},
		Replay:    replay,
		WaitArm:   testwait.BoundArm(t),
	}
	for _, change := range adjust {
		change(&options)
	}
	if err := tokens.Serve(options); err != nil {
		t.Fatalf("build the broker-token verifier: %v", err)
	}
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
