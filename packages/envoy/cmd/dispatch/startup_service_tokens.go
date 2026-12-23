package main

// prepareServiceTokens builds the service-account token verifier. Its discovery starts only in
// startIssuers.
func (state *startupState) prepareServiceTokens() {
	serviceTokens := serviceTokenVerifier(state.boot)
	if serviceTokens != nil {
		logServiceTokens(state.boot)
	}
	state.serviceTokens = serviceTokens
}

// startIssuers starts the background discovery of the sign-in issuer and the service-token
// issuer, each a job of the roles that serve the API, and records each one it starts for /healthz
// (issuerHealth). A step-on process starts them only once the registry has admitted it
// (registerBeforeLoops), with the outbox and the loops after them; a step-off process starts them
// at the same point of its boot.
func (state *startupState) startIssuers() {
	runner := &state.runner
	if signIn := state.signIn; signIn != nil && runner.allows(jobSignIn) {
		// Boot pass with retries.
		runner.startJob(jobSignIn, func() { signIn.Run(state.ctx) })
		state.issuerHealth.signIn = signIn
	}
	if serviceTokens := state.serviceTokens; serviceTokens != nil && runner.allows(jobServiceTokens) {
		// Boot pass with retries.
		runner.startJob(jobServiceTokens, func() { serviceTokens.Run(state.ctx) })
		state.issuerHealth.serviceTokens = serviceTokens
	}
}
