package natscallout

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

// DecideBudget is how long the service has for the decision about a question of the hub.
const DecideBudget = decideBudget

// The labels of the refusals that a program tells apart when it asks itself.
const (
	LabelBrokerUnreachable = labelBrokerUnreachable
	LabelBudget            = labelBudget
	LabelPathTryAgain      = labelPathTryAgain
	LabelServiceNotListed  = labelServiceNotListed
)

// DecideWithin decides req as a service does that took it from the hub: within DecideBudget, and with a place for its
// commits, so that one on a slow disk has the time that it has there. Decide alone gives it no more than a read.
func DecideWithin(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, *Refusal) {
	clk := deps.clock()
	turn := &turn{deciding: make(chan struct{}, 1), committing: make(chan struct{}, 1), ends: clk.Now().Add(DecideBudget)}
	ctx, cancel := clk.WithDeadline(ctx, turn.ends)
	defer cancel()
	defer turn.leave()
	_ = turn.take(ctx, turn.deciding)
	return (&answerer{deps: deps, services: services, decide: Decide, clock: clk}).decideWithin(ctx, turn)(req)
}
