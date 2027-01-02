//go:build testhooks

package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Another process can make the session's consumer again, under the same name and from an earlier
// message, while a relay's restart keeps the one it read. The new consumer delivers a message again
// that the relay had completed. Where the delivery ledger holds the session's answer, the relay acks
// the message rather than hand it to the session again. Where the ledger has lost the answer, the
// relay hands it again and counts no second receipt or completion of it: the start names the floor of
// the consumer that stands, so the relay still knows the message as done.
func TestAConsumerMadeAgainUnderARelaysRestartCountsNoMessageTwice(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("the ledger holds the answer: %t", answered), func(t *testing.T) {
			t.Parallel()
			testAConsumerMadeAgainUnderARelaysRestartCountsNoMessageTwice(t, answered)
		})
	}
}

func testAConsumerMadeAgainUnderARelaysRestartCountsNoMessageTwice(t *testing.T, answered bool) {
	rig := startOutcomeRig(t)
	sessionID := fmt.Sprintf("ses_outcome_made_again_%t", answered)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	done, doneSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	doneFrames := standIn.receive(t, 1)
	requireFrames(t, doneFrames, done)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	awaitAckState(t, rig.consumers, sessionID, 0, doneSeq)
	if !answered {
		forgetAnswer(t, rig.relayRig, sessionID, doneFrames[0], doneSeq)
	}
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
		if err := deleteStoredConsumer(t, rig.harness.client.Conn, before.Name); err != nil {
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
	again, sent, redelivered := []contracts.Envelope{open}, 4.0, 1.0
	if !answered {
		again, sent, redelivered = []contracts.Envelope{done, open}, 5, 2
	}
	requireFrames(t, standIn.receive(t, len(again)), again...)
	if !made.Load() {
		t.Fatal("the plant did not take: the restart came to no second update of its consumer")
	}
	marker, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent, outcomeSeries(outcomeRedelivered): redelivered})
	awaitAckState(t, rig.consumers, sessionID, 1, doneSeq)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 3})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeDone): 2, handoverReceiptsMetric: 0, openReceiptsTotalMetric: 0, openReceiptsMetric: 1,
	})
}

func forgetAnswer(t *testing.T, rig *relayRig, sessionID string, frame relayedFrame, seq uint64) {
	t.Helper()
	ledger := rig.relays.answerLedger()
	answerKey := relayAnswerKey(frame.msg.Header.Get(bus.RelayHeaderStreamID), seq, frameStoredAt(t, frame))
	state, err := openListenerState(t.Context(), rig.harness.client.Conn, 1, listenerStateRequestWait)
	if err == nil {
		err = state.Legacy().Delete(ledger.Key(answerKey, sessionID))
	}
	if err != nil {
		t.Fatalf("remove from the delivery ledger %s's answer to message %d: %v", sessionID, seq, err)
	}
	if held, err := ledger.WasAnswered(answerKey, sessionID); held || err != nil {
		t.Fatalf("the delivery ledger still holds %s's answer to message %d: %t, %v", sessionID, seq, held, err)
	}
}

// A relay's first start takes its boundary from the stream's end as its create read it, so a message
// that is stored after that read, before the restart puts its resume record back, was handed to no
// relay. Control: a boundary at that record.
func TestAMessageStoredWhileAStartMakesTheConsumerAgainIsNoReceiptAfterAHandOver(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_outcome_stored_in_start"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	held, heldSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	pullAsAnEndedListener(t, rig.relayRig, sessionID, heldSeq)
	leavePullRequest(t, rig.relayRig, sessionID)

	consumers, stored := rig.deps.consumers.consumers, make(chan contracts.Envelope, 1)
	consumers.SetCreateFault(func(string) error {
		consumers.SetCreateFault(nil)
		later, _ := storeAs(t, rig.relayRig, sessionID, "done-")
		stored <- later
		return nil
	})
	rig.relays.setOwned(endlessTerm())
	later := testwait.Receive(t, "the relay's first start to come to its create", stored)
	requireFrames(t, standIn.receive(t, 2), held, later)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 1})
}

// A later start of one of the relay's runs that recreated the consumer raises the boundary to the
// stream's last sequence that start read: a message stored while the run paused, above the first
// start's boundary, and the unanswered frame the pause kept as its probe, are first received after
// the recreation of the paused run's rewind, which the session's registration of a new topic makes
// (followDuringPause) while a pull request waits (leavePullWaiting), and count as receipts after a
// hand-over.
func TestARecreationRaisesTheBoundary(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("the stream read after its create refused: %t", refused), func(t *testing.T) {
			t.Parallel()
			testARecreationRaisesTheBoundary(t, refused)
		})
	}
}

func testARecreationRaisesTheBoundary(t *testing.T, refused bool) {
	url := testnats.URL(t)
	stall := startSubjectStallRelay(t, url)
	rig := outcomeRigOver(relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, stall.relayed), url), url, relayPauseFirst, relayPauseMax, nil))
	rig.deps.consumers.consumerCounts = newSessionConsumerCounts(rig.met)
	_, logged := withRelayLog(t, rig)
	rig.relays.setOwned(endlessTerm())
	const sessionID = "ses_outcome_recreation"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	first := rig.awaitStarted(t, sessionID)
	unanswered, _ := rig.pauseOn(t, standIn, sessionID)
	late, lateSeq := storeAs(t, rig.relayRig, sessionID, "silent-")
	if lateSeq <= first.boundary || unanswered.seq <= first.boundary {
		t.Fatalf("the messages are at %d and %d, want both above the first start's boundary %d", unanswered.seq, lateSeq, first.boundary)
	}

	refuse := func() {}
	if refused {
		refuse = refuseStreamReadAfterCreate(t, stall, rig.deps.consumers.consumers, testnats.Connect(t, url))
	}
	leavePullWaiting(t, rig.harness.client.Conn, sessionID)
	rig.followDuringPause(t, sessionID, pauseFollowedTopic)
	refuse()
	firstCopy := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{firstCopy}, unanswered.item)
	if view, _ := rig.relayOf(sessionID); view.boundary < lateSeq {
		t.Fatalf("after the recreation the relay's boundary is %d, want it raised to the stream's last sequence, at or above %d", view.boundary, lateSeq)
	}
	standIn.reply(firstCopy, bus.RelayReplyReceived)
	lateFrame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{lateFrame}, late)
	standIn.reply(lateFrame, bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, consumerRestartsMetric + `{reason="` + consumerRestartRedeliver + `"}`: 1})
	if records := relayRecordsIn(logged.String(), relayEventConsumerRecreated, map[string]any{"session_id": sessionID}); len(records) != 1 {
		t.Errorf("the recreation wrote %d consumer_recreated records, want one: %v", len(records), records)
	}
	requireRewinds(t, rig.relayRig, sessionID, relayRewindWakeFilterChanged.String())
}

func refuseStreamReadAfterCreate(t *testing.T, stall *subjectStallRelay, consumers *bus.SessionConsumers, admin *natsgo.Conn) func() {
	t.Helper()
	const read = "$JS.API.STREAM.INFO." + bus.Stream
	stall.pass(`"subjects_filter"`)
	consumers.SetCreateFault(func(string) error {
		consumers.SetCreateFault(nil)
		stall.stallFirst(1, read)
		return nil
	})
	return func() {
		t.Helper()
		dropped := testwait.Next(t, "the restart to read the stream after its create", &stall.dropped, func(request droppedRequest) bool { return request.subject == read })
		answerDropped(t, admin, dropped, leaderlessStreamAnswer)
	}
}
