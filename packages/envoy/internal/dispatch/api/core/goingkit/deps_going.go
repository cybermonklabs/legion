package goingkit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type GoingDeps struct {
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
	Decider       *Decider
	WritesChanges bool
	WebSearch     websearch.Provider
	// WouldDeliver says whether a change's event would reach an agent session, and on which owner
	// subjects it is sent, so that Auto-review makes its row wait (cmd/dispatch:
	// outbox.WouldDeliver). Nil makes every such row wait.
	WouldDeliver DeliveryRule
	// WouldDeliverStored is WouldDeliver over the events a write stored in its open transaction,
	// which Auto-review checks before the write of a row it passed commits (cmd/dispatch:
	// outbox.WouldDeliverStored). Nil puts every such row back to wait.
	WouldDeliverStored StoredDeliveryRule
	GoingRunEvents     *GoingRunEventSignal
	// GoingRunLease replaces how far ahead the server answering a run renews the run's lease
	// while the run works (goingRunLease, going.go). Zero keeps thirty seconds; only a test sets
	// a shorter one, so a row that holds a run past several terms of its lease runs in seconds.
	GoingRunLease time.Duration
	// PlanListedRows replaces the most rows that a plan's read of a list takes (question.ListedRows,
	// 3,000). Zero keeps it; only a test sets fewer, so that a list longer than a plan reads is made
	// of a few hundred records.
	PlanListedRows int
	GoingWriterTestHooks
}
