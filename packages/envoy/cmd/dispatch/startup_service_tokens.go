package main

func (state *startupState) prepareServiceTokens() {
	serviceTokens := serviceTokenVerifier(state.boot)
	if serviceTokens != nil {
		logServiceTokens(state.boot)
	}
	state.serviceTokens = serviceTokens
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
}
