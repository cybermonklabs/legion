package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A topic publish's deadline is the request's arrival plus the route's budget
// (listenerSendRequestBudget) on the listener's clock, a moment fixed at the arrival. The publish is
// held at its call (listenerDeps.publishAck), handed exactly the context the route passes, until
// that context ends. The arrival is read before the body, and the clock moves 250 ms while the
// handler waits for it, so a budget begun at the deadline's own line would end at the arrival
// plus 3.75 s: the row waits for the deadline armed on the fake at the arrival plus the budget
// while the publish is held, requires the publish still held a nanosecond before it and ended at
// it (heldRouteRead.requireEndsAt), and the route to answer the bus-unavailable 503 with
// Retry-After 1. A fake's context reports its parent's deadline and never its own, so the row
// reads the moment by what the fake has armed and by the move that ends the publish.
// TestASendAndAPublishAnswerABusThatStoppedAnsweringInsideTheBudget holds the same budget on the
// real clock.
func TestATopicPublishsDeadlineIsItsArrivalPlusTheBudgetOnTheListenersClock(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	start := time.Now().Add(time.Hour)
	fake := rig.onFakeClock(t, start)
	read := newHeldRouteRead()
	rig.deps.publishAck = func(ctx context.Context, _ contracts.Envelope) (bus.StoredAck, error) {
		read.hold(ctx)
		return bus.StoredAck{}, ctx.Err()
	}
	request, body := pipedPublish()
	publish := rig.startPublish(t, fake, request, body.end)
	testwait.Receive(t, "the handler's first read of the body, after its arrival", body.read)
	fake.Set(start.Add(250 * time.Millisecond))
	body.send(messageJSON(t, map[string]any{"topic": "notifications.team.budget-clock-" + id.New(), "source_session": "ses_budget_clock_sender", "message": countedMessage}, nil))
	read.awaitStarted(t, "the topic publish", publish.served)
	read.requireEndsAt(t, fake, "the topic publish", "the publish's deadline, the arrival plus the route's budget", start.Add(listenerSendRequestBudget))
	answer := publish.answer(t)
	if answer.status != http.StatusServiceUnavailable || answer.retryAfter != "1" {
		t.Fatalf("the publish whose budget ended answered %d with Retry-After %q: %s; want the bus-unavailable 503 with Retry-After 1", answer.status, answer.retryAfter, answer.raw)
	}
	answer.requireOutcome(t, "the publish whose budget ended", outcomeBusUnavailable)
}
