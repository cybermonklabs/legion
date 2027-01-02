package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

func (state *startupState) prepareServiceTokens() {
	serviceTokens := serviceTokenVerifier(state.boot)
	if serviceTokens != nil {
		logServiceTokens(state.boot)
	}
	state.serviceTokens = serviceTokens
	state.serviceEnds = serviceEndChecker(state.boot)
}

func (state *startupState) startIssuers() {
	runner := &state.runner
	if signIn := state.signIn; signIn != nil && runner.allows(jobSignIn) {
		runner.startJob(jobSignIn, func() { signIn.Run(state.ctx) })
		state.issuerHealth.signIn = signIn
	}
	if serviceTokens := state.serviceTokens; serviceTokens != nil && runner.allows(jobServiceTokens) {
		runner.startJob(jobServiceTokens, func() { serviceTokens.Run(state.ctx) })
		state.issuerHealth.serviceTokens = serviceTokens
	}
	if serviceEnds := state.serviceEnds; serviceEnds != nil && runner.allows(jobServiceEnds) {
		runner.startJob(jobServiceEnds, func() { serviceEnds.Run(state.ctx) })
		state.issuerHealth.serviceEnds = &serviceEndsGate{ends: serviceEnds, anotherAdmits: func(ctx context.Context) (bool, error) {
			return processes.AnyAdmitsServices(ctx, state.database.Pool)
		}}
	}
}
