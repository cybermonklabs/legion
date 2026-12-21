package api

type goingDeps struct {
	// Answerer answers one question from what Dispatch holds, for the three going
	// routes; nil means the deployment configured no model, where a run is still recorded and
	// its stream carries the error frame contracts.GoingErrorNoModelConfigured, and the
	// capability route says no model is configured.
	Answerer Answerer
	// GoingFrozenSearch, where a test process sets it (cmd/dispatch:
	// DISPATCH_TEST_GOING_FROZEN_SEARCH, under the test hooks), gives the card's seeding search
	// production's frozen answer to the question in place of the local search (goingSearch). Nil
	// is a deployment's, which searches its own store.
	GoingFrozenSearch *GoingFrozenSearch
}

type GoingDepsInput struct {
	// Answerer answers a going request's question; nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer Answerer
	// GoingFrozenSearch is the card's frozen seeding search; see Deps.GoingFrozenSearch.
	GoingFrozenSearch *GoingFrozenSearch
}
