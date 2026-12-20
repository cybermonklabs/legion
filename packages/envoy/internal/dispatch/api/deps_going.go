package api

type goingDeps struct {
	// Answerer answers one question from what Dispatch holds, for the three going
	// routes; nil means the deployment configured no model, where a run is still recorded and
	// its stream carries the error frame contracts.GoingErrorNoModelConfigured, and the
	// capability route says no model is configured.
	Answerer Answerer
}

type GoingDepsInput struct {
	// Answerer answers a going request's question; nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer Answerer
}
