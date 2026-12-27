package main

func (state *startupState) prepareServiceTokens() {
	serviceTokens := serviceTokenVerifier(state.boot)
	if serviceTokens != nil {
		logServiceTokens(state.boot)
	}
	state.serviceTokens = serviceTokens
}

func (state *startupState) startIssuers() {
	if state.signIn != nil {
		go state.signIn.Run(state.ctx)
	}
	if state.serviceTokens != nil {
		go state.serviceTokens.Run(state.ctx)
	}
}
