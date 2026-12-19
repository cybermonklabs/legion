package main

import "github.com/sjawhar/envoy/internal/oidc"

func (state *startupState) startServiceTokens() {
	runner := &state.runner
	var serviceTokens *oidc.VerifierSet
	if runner.allows(jobServiceTokens) {
		serviceTokens = serviceTokenVerifier(state.boot)
		if serviceTokens != nil {
			logServiceTokens(state.boot)
			// Boot pass with retries.
			runner.startJob(jobServiceTokens, func() { serviceTokens.Run(state.ctx) })
			state.issuerHealth.serviceTokens = serviceTokens
		}
	}
	state.serviceTokens = serviceTokens
}
