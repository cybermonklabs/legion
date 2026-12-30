package api

import "time"

type goingDeps struct {
	// Answerer answers one question from what Dispatch holds, for the three going
	// routes; nil means the deployment configured no model, where a run is still recorded and
	// its stream carries the error frame contracts.GoingErrorNoModelConfigured, and the
	// capability route says no model is configured.
	Answerer Answerer
	// AnswerModel is the model the Answerer asks, the command bar's group's deployment
	// (cmd/dispatch: DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT), which the capability route names so an
	// operator compares deployments; "" where no model is configured.
	AnswerModel string
	// Decider serves typed decisions on the leased command-bar socket.
	Decider *Decider
	// ChangeWriter writes the words of a planned change that the person did not give. A server
	// with it and a Decider turns command-bar requests into plans.
	ChangeWriter ChangeWriter
	// GoingFrozenSearch, where a test process sets it (cmd/dispatch:
	// DISPATCH_TEST_GOING_FROZEN_SEARCH, under the test hooks), gives the card's seeding search
	// production's frozen answer to the question in place of the local search (goingSearch). Nil
	// is a deployment's, which searches its own store.
	GoingFrozenSearch *GoingFrozenSearch
	GoingRunEvents    *GoingRunEventSignal
	// GoingRunLease replaces how far ahead the server answering a run renews the run's lease
	// while the run works (goingRunLease, going.go). Zero keeps thirty seconds; only a test sets
	// a shorter one, so a row that holds a run past several terms of its lease runs in seconds.
	GoingRunLease time.Duration
}

type GoingDepsInput struct {
	// Answerer answers a going request's question; nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer Answerer
	// AnswerModel is the model the Answerer asks; see Deps.AnswerModel.
	AnswerModel string
	// Decider serves typed decisions; see Deps.Decider.
	Decider *Decider
	// ChangeWriter writes a planned change's missing words; see Deps.ChangeWriter.
	ChangeWriter ChangeWriter
	// GoingFrozenSearch is the card's frozen seeding search; see Deps.GoingFrozenSearch.
	GoingFrozenSearch *GoingFrozenSearch
	GoingRunEvents    *GoingRunEventSignal
	// GoingRunLease replaces the thirty-second lease of a run; see Deps.GoingRunLease.
	GoingRunLease time.Duration
}
