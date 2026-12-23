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
// issuer. A step-on process starts them only once the registry has admitted it
// (registerBeforeLoops), with the outbox and the loops after them; a step-off process starts them
// at the same point of its boot.
func (state *startupState) startIssuers() {
	if state.signIn != nil {
		// Boot pass with retries.
		go state.signIn.Run(state.ctx)
	}
	if state.serviceTokens != nil {
		// Boot pass with retries.
		go state.serviceTokens.Run(state.ctx)
	}
}
