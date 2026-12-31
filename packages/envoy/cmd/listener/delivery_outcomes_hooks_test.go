//go:build testhooks

package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// Another process can make the session's consumer again, under the same name and from an earlier
// message, while a relay's restart keeps the one it read. The new consumer delivers a message again
// that the relay had completed, and the relay counts no second receipt or completion of it: the
// start names the floor of the consumer that stands, so the relay still knows the message as done.
func TestAConsumerMadeAgainUnderARelaysRestartCountsNoMessageTwice(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_made_again"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	done, doneSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), done)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	awaitAckState(t, rig.consumers, sessionID, 0, doneSeq)
	open, _ := storeAs(t, rig.relayRig, sessionID, "open-")
	requireFrames(t, standIn.receive(t, 1), open)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2})

	var made atomic.Bool
	consumers := rig.deps.consumers.consumers
	other, err := bus.ConnectSessionConsumers([]string{rig.url}, 0, nil, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the other process: %v", err)
	}
	t.Cleanup(other.Close)
	consumers.SetRequeueHold(func(ctx context.Context) error {
		if made.Swap(true) {
			return nil
		}
		before, err := consumers.Info(ctx, sessionID)
		if err != nil {
			return err
		}
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, before.Name); err != nil {
			return err
		}
		start, err := other.Ensure(ctx, sessionID, before.Config.FilterSubjects, before.Config.OptStartSeq)
		if err == nil && (!start.Created || start.StartSeq > doneSeq) {
			err = fmt.Errorf("the other process's create = %+v, want one from message %d or before", start, doneSeq)
		}
		return err
	})
	t.Cleanup(func() { consumers.SetRequeueHold(nil) })
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFrames(t, standIn.receive(t, 2), done, open)
	if !made.Load() {
		t.Fatal("the plant did not take: the restart came to no second update of its consumer")
	}
	marker, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 5, outcomeSeries(outcomeRedelivered): 2})
	awaitAckState(t, rig.consumers, sessionID, 1, doneSeq)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 3})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeDone): 2, handoverReceiptsMetric: 0, openReceiptsTotalMetric: 0, openReceiptsMetric: 1,
	})
}
