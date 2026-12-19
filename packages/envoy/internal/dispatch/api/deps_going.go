package api

// goingDeps holds the going module's part of Deps.
type goingDeps struct {
	// Answerer answers one question from what Dispatch holds (INFRA-1279), for the three going
	// routes; nil means the deployment configured no model, where a run is still recorded and
	// its stream carries the error frame contracts.GoingErrorNoModelConfigured, and the
	// capability route says no model is configured.
	Answerer Answerer
}

// GoingDepsInput holds the going module's part of DepsInput.
type GoingDepsInput struct {
	// Answerer answers a going request's question (INFRA-1279); nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer Answerer
}

func newGoingDeps(input GoingDepsInput) goingDeps {
	return goingDeps{Answerer: input.Answerer}
}
