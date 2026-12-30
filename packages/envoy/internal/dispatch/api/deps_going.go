package api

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
	// WouldDeliver says whether a change's event would reach an agent session, and on which owner
	// subjects it is sent, so that Auto-review makes its row wait (cmd/dispatch:
	// outbox.WouldDeliver). Nil makes every such row wait.
	WouldDeliver DeliveryRule
	// WouldDeliverStored is WouldDeliver over the events a write stored in its open transaction,
	// which Auto-review checks before the write of a row it passed commits (cmd/dispatch:
	// outbox.WouldDeliverStored). Nil puts every such row back to wait.
	WouldDeliverStored StoredDeliveryRule
	// GoingFrozenSearch, where a test process sets it (cmd/dispatch:
	// DISPATCH_TEST_GOING_FROZEN_SEARCH, under the test hooks), gives the card's seeding search
	// production's frozen answer to the question in place of the local search (goingSearch). Nil
	// is a deployment's, which searches its own store.
	GoingFrozenSearch *GoingFrozenSearch
	GoingRunEvents    *GoingRunEventSignal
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
	// WouldDeliver is Auto-review's delivery rule; see Deps.WouldDeliver.
	WouldDeliver DeliveryRule
	// WouldDeliverStored is its rule over stored events; see Deps.WouldDeliverStored.
	WouldDeliverStored StoredDeliveryRule
	// GoingFrozenSearch is the card's frozen seeding search; see Deps.GoingFrozenSearch.
	GoingFrozenSearch *GoingFrozenSearch
	GoingRunEvents    *GoingRunEventSignal
}
