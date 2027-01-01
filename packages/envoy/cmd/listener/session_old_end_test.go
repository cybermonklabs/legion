package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const relayAsksAgainWithin = 30 * time.Second

type questionClock struct {
	*clocktest.Fake
	waits chan struct{}
}

func (c *questionClock) Sleep(ctx context.Context, d time.Duration) error {
	if d != relaySettleEvery {
		return c.Fake.Sleep(ctx, d)
	}
	timer := c.NewTimer(d)
	defer timer.Stop()
	c.waits <- struct{}{}
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *questionClock) awaitQuestionArmed(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the relay to wait for its next question about the stream's end", c.waits)
}

func (c *questionClock) askAgain(t *testing.T) {
	t.Helper()
	if relaySettleEvery > relayAsksAgainWithin {
		t.Fatalf("the relay waits %s before it asks again about the stream's end; want at most %s", relaySettleEvery, relayAsksAgainWithin)
	}
	c.Advance(relaySettleEvery)
}

func relayRigOverThreeCopies(t *testing.T) (*relayRig, *testnats.ThreeCopies, *questionClock) {
	t.Helper()
	url := testnats.URL(t)
	copies := testnats.StartThreeCopies(t, url, bus.Stream)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, copies.URL(), nil, nil)
	consumers.deps.known = openKnownSessionsOn(t, consumers.harness.client.Conn, time.Now)
	consumers.harness.config.known = consumers.deps.known
	rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	clk := &questionClock{Fake: clocktest.New(time.Unix(0, 0)), waits: make(chan struct{}, 64)}
	rig.relays.clock = clk
	holdRouteBounds(rig.deps)
	return rig, copies, clk
}

func handOverDirectly(t *testing.T, rig *relayRig, sessionID string, n int) (items []contracts.Envelope, seqs []uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the consumer of %s: %v", sessionID, err)
	}
	defer pull.Stop()
	for range n {
		item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != seq {
			t.Fatalf("the consumer of %s handed over seq %d, %v; want %d", sessionID, msg.StreamSeq, err, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
		items, seqs = append(items, item), append(seqs, seq)
	}
	return items, seqs
}

func TestARelayGoesOnDeliveringOverAnOldEndAndRestartsOnceTheStreamLostMessages(t *testing.T) {
	t.Parallel()
	rig, copies, clk := relayRigOverThreeCopies(t)
	const sessionID = "ses_old_end_relay"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	handled, seqs := handOverDirectly(t, rig, sessionID, 3)
	awaitAcked(t, rig.consumers, sessionID, seqs[2])
	made, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}

	copies.NameEnd(seqs[0], 0)
	rig.relays.setOwned(endlessTerm())
	clk.awaitQuestionArmed(t)
	meanwhile, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), meanwhile)
	awaitAcked(t, rig.consumers, sessionID, seq)

	for _, answered := range []time.Duration{time.Minute, 150 * time.Second} {
		copies.NameEnd(seqs[0], answered)
		clk.askAgain(t)
		clk.awaitQuestionArmed(t)
	}
	if info, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil || !info.Created.Equal(made.Created) {
		t.Fatalf("the consumer over the old end is %+v, %v; want the one created at %s", info, err, made.Created)
	}

	copies.StoreLaterFromEverywhere(seqs[0])
	copies.NameEnd(seqs[0], testnats.PastServerClocks)
	clk.askAgain(t)
	again := standIn.receive(t, 4)
	requireFrames(t, again, append(handled, meanwhile)...)
	for i, frame := range again {
		requireFrameGap(t, frame, i == 0)
	}
	rig.requireOneLogLine(t, "WARN", clampedStartLine, sessionID, map[string]any{"asked_start": seq + 1, "stream_last_seq": seqs[0]})
}

func TestARelayThatRestartsOverALossAcksFromTheLedgerACopyWithTheStoredTimeTheSessionAnswered(t *testing.T) {
	t.Parallel()
	rig, copies, clk := relayRigOverThreeCopies(t)
	const sessionID = "ses_old_end_same_message"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	handled, seqs := handOverDirectly(t, rig, sessionID, 3)
	awaitAcked(t, rig.consumers, sessionID, seqs[2])

	copies.NameEnd(seqs[0], 0)
	rig.relays.setOwned(endlessTerm())
	clk.awaitQuestionArmed(t)
	answered, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), answered)
	awaitAcked(t, rig.consumers, sessionID, seq)
	for _, in := range []time.Duration{time.Minute, 150 * time.Second} {
		copies.NameEnd(seqs[0], in)
		clk.askAgain(t)
		clk.awaitQuestionArmed(t)
	}

	copies.StoreLaterFrom(seqs[0])
	copies.NameEnd(seqs[0], testnats.PastServerClocks)
	clk.askAgain(t)
	again := standIn.receive(t, len(handled))
	requireFrames(t, again, handled...)
	for i, frame := range again {
		requireFrameGap(t, frame, i == 0)
	}
	testwait.Eventually(t, "the relay to acknowledge from the delivery ledger the copy the session answered before the loss", func() bool {
		logs, fields := rig.harness.logs.String(), map[string]any{"session_id": sessionID, "stream_seq": float64(seq)}
		return len(linesIn(logs, relayAnsweredBeforeLine, fields))+len(linesIn(logs, relayAnsweredBeforeUnacked, fields)) > 0
	})
	rig.noneThroughMarker(t, standIn, sessionID)
}

func TestARelayAsksAgainByItselfUntilItIsKnownWhetherTheStreamLostMessages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		newMessages bool
		settle      func(copies *testnats.ThreeCopies, seqs []uint64)
		lost        bool
	}{
		{"the consumer hands over nothing and the end does not move for two minutes", false,
			func(copies *testnats.ThreeCopies, seqs []uint64) { copies.NameEnd(seqs[0], 2*time.Minute) }, true},
		{"new messages come and the stream lost nothing", true,
			func(copies *testnats.ThreeCopies, _ []uint64) { copies.NameTrueEnd() }, false},
		{"new messages come and the stream grew past the position after a loss", true,
			func(copies *testnats.ThreeCopies, seqs []uint64) {
				copies.StoreLaterFromEverywhere(seqs[1])
				copies.NameTrueEnd()
			}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, copies, clk := relayRigOverThreeCopies(t)
			const sessionID = "ses_old_end_asks"
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			handled, seqs := handOverDirectly(t, rig, sessionID, 3)
			awaitAcked(t, rig.consumers, sessionID, seqs[2])
			copies.NameEnd(seqs[0], 0)
			rig.relays.setOwned(endlessTerm())
			clk.awaitQuestionArmed(t)
			looks := []time.Duration{time.Minute}
			if row.newMessages {
				looks = append(looks, 2*time.Minute, 3*time.Minute)
			}
			for _, answered := range looks {
				if row.newMessages {
					item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
					requireFrames(t, standIn.receive(t, 1), item)
					awaitAcked(t, rig.consumers, sessionID, seq)
					handled = append(handled, item)
				}
				copies.NameEnd(seqs[0], answered)
				clk.askAgain(t)
				clk.awaitQuestionArmed(t)
			}
			row.settle(copies, seqs)
			clk.askAgain(t)
			if !row.lost {
				awaitLines(t, rig, "the stream's end covers the session's position again", sessionID, 1)
				rig.noneThroughMarker(t, standIn, sessionID)
				return
			}
			again := standIn.receive(t, len(handled))
			requireFrames(t, again, handled...)
			for i, frame := range again {
				requireFrameGap(t, frame, i == 0)
			}
		})
	}
}

func TestARunningRelayLooksByItselfOnceARegistrationFoundAnOldEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		lost, another bool
	}{
		{"the stream lost nothing", false, false},
		{"new messages filled the sequences that the stream lost", true, false},
		{"another listener answers, and the stream lost nothing", false, true},
		{"another listener answers, and new messages filled the sequences that the stream lost", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, copies, clk := relayRigOverThreeCopies(t)
			const sessionID = "ses_old_end_heard"
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.relays.setOwned(endlessTerm())
			rig.subscribe(t, consumerRegistrationIn(t, sessionID, "epoch-1", "/work/before"))
			var sent []contracts.Envelope
			var seqs []uint64
			relay := func() {
				t.Helper()
				item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
				requireFrames(t, standIn.receive(t, 1), item)
				awaitAcked(t, rig.consumers, sessionID, seq)
				sent, seqs = append(sent, item), append(seqs, seq)
			}
			for range 3 {
				relay()
			}

			answering := rig.sessionConsumerRig
			if row.another {
				answering = newSessionConsumerRigWithConnections(t, relayRigClient(t, rig.url), rig.url, copies.URL(), nil, nil)
			}
			copies.NameEnd(seqs[0], 0)
			requireAnswerGap(t, answering.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), seqs[2])), false)
			clk.awaitQuestionArmed(t)
			relay()
			if row.lost {
				copies.StoreLaterFrom(seqs[1])
			}
			copies.NameTrueEnd()
			clk.askAgain(t)
			if !row.lost {
				awaitLines(t, rig, "the stream's end covers the session's position again", sessionID, 1)
				rig.noneThroughMarker(t, standIn, sessionID)
				return
			}
			again := standIn.receive(t, len(sent))
			requireFrames(t, again, sent...)
			for i, frame := range again {
				requireFrameGap(t, frame, i == 0)
			}
		})
	}
}

func TestARelayGoesOnWithItsConsumerOnceTheTrueEndIsNamed(t *testing.T) {
	t.Parallel()
	rig, copies, clk := relayRigOverThreeCopies(t)
	const sessionID = "ses_true_end_relay"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	_, seqs := handOverDirectly(t, rig, sessionID, 3)
	awaitAcked(t, rig.consumers, sessionID, seqs[2])

	copies.NameEnd(seqs[0], 0)
	rig.relays.setOwned(endlessTerm())
	clk.awaitQuestionArmed(t)
	copies.NameTrueEnd()
	clk.askAgain(t)
	awaitLines(t, rig, "the stream's end covers the session's position again", sessionID, 1)
	rig.noneThroughMarker(t, standIn, sessionID)
	if lines := rig.logLines(t, clampedStartLine, sessionID); len(lines) != 0 {
		t.Fatalf("the relay created the consumer again: %v", lines)
	}
}

func TestARegistrationWithoutAConsumerIsRefusedWhileNATSNamesAnOldEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle func(copies *testnats.ThreeCopies, end uint64)
		lost   bool
	}{
		{"the true end is named", func(copies *testnats.ThreeCopies, _ uint64) { copies.NameTrueEnd() }, false},
		{"the stream stored a later message before the position", func(copies *testnats.ThreeCopies, end uint64) { copies.StoreLaterFrom(end) }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registerOverAnOldEnd(t, row.settle, row.lost)
		})
	}
}

func registerOverAnOldEnd(t *testing.T, settle func(copies *testnats.ThreeCopies, end uint64), lost bool) {
	t.Helper()
	url := testnats.URL(t)
	copies := testnats.StartThreeCopies(t, url, bus.Stream)
	rig := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, copies.URL(), nil, nil)
	const sessionID = "ses_old_end_registered"
	var last uint64
	for range 3 {
		last = rig.store(t, contracts.LegacyAgentSubject("ses_old_end_bystander"))
	}
	registration := consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), last)

	for _, answered := range []time.Duration{0, testnats.PastServerClocks} {
		copies.NameEnd(last-2, answered)
		rig.refusedSubscribe(t, registration).requireRefused(t, http.StatusServiceUnavailable, refusal.ConsumerError.String())
		rig.requireNothingWritten(t, sessionID)
		if info, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("the refused registration left the consumer %+v, %v; want none", info, err)
		}
	}

	settle(copies, last-2)
	answer, want := rig.subscribe(t, registration), last+1
	if lost {
		want, _ = rig.streamSeqs(t)
	}
	requireAnswerGap(t, answer, lost)
	if answer.Delivery.ConsumerStart != want {
		t.Fatalf("the registration once it is known answered %s; want a consumer at %d", answer.raw, want)
	}
}

func confirmingRegistration(t *testing.T, sessionID string, confirmed *listenerwire.GapKey) string {
	t.Helper()
	registration, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: sessionID, SelfSubscribed: true, Topics: []string{},
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1", ConfirmsGap: true, ConfirmedGap: confirmed}})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	return string(registration)
}

func confirmBefore(t *testing.T, rig *relayRig, sessionID string, front session.ExpiryKey) {
	t.Helper()
	streamID := rig.streamID(t)
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		record.Expiry.Confirm(front)
		return nil
	}); err != nil {
		t.Fatalf("record that %s confirmed the front %d: %v", sessionID, front.Sequence, err)
	}
	awaitConfirmed(t, rig, sessionID, front)
}

func awaitConfirmed(t *testing.T, rig *relayRig, sessionID string, key session.ExpiryKey) {
	t.Helper()
	testwait.Eventually(t, "the session's record to hold the confirmation", func() bool {
		record, _ := rig.deps.known.Get(sessionID)
		return record.Expiry.HasConfirmed(key)
	})
}

func TestARelaysOwnStartAfterALossTellsTheGapOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		oneCopy   bool
		confirmed uint64
	}{
		{"on a stream of three copies", false, 0},
		{"on a stream of one copy", true, 0},
		{"to a session that confirmed a later front before", false, 5000},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, copies, clk := relayRigOverThreeCopies(t)
			const sessionID = "ses_old_end_told_once"
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, confirmingRegistration(t, sessionID, nil))
			handled, seqs := handOverDirectly(t, rig, sessionID, 3)
			awaitAcked(t, rig.consumers, sessionID, seqs[2])
			streamID := rig.streamID(t)
			first, _ := rig.streamSeqs(t)
			front := session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: max(first, 2) - 1}
			if row.confirmed != 0 {
				front.Sequence = row.confirmed
				confirmBefore(t, rig, sessionID, front)
			}

			copies.NameEnd(seqs[0], 0)
			if row.oneCopy {
				copies.CountOneCopy()
			}
			rig.relays.setOwned(endlessTerm())
			if !row.oneCopy {
				clk.awaitQuestionArmed(t)
				copies.StoreLaterFrom(seqs[0])
				copies.NameEnd(seqs[0], testnats.PastServerClocks)
				clk.askAgain(t)
			}
			again := standIn.receive(t, 3)
			requireFrames(t, again, handled...)
			for i, frame := range again {
				requireFrameGap(t, frame, i == 0)
			}
			want := front
			if row.confirmed != 0 {
				info, err := rig.consumers.Info(testwait.Context(t), sessionID)
				if err != nil {
					t.Fatalf("read the consumer of %s: %v", sessionID, err)
				}
				want = *session.StartKey(streamID, info.Created)
			}
			header := again[0].msg.Header
			told := listenerwire.GapKey{StreamID: header.Get(bus.RelayHeaderGapStreamID)}
			if told.Sequence, _ = strconv.ParseUint(header.Get(bus.RelayHeaderGapStreamSeq), 10, 64); told != listenerwire.GapKey(want) {
				t.Fatalf("the gap's key is %+v; want %+v", told, want)
			}

			copies.NameTrueEnd()
			rig.subscribe(t, confirmingRegistration(t, sessionID, &told))
			awaitConfirmed(t, rig, sessionID, want)
			record, _ := rig.deps.known.Get(sessionID)
			if got := record.Expiry.ConfirmedPosition(streamID); got != front.Sequence {
				t.Fatalf("the confirmed front is %d after the session confirmed the gap; want %d", got, front.Sequence)
			}
			rig.relays.clearOwned(nil)
			whole, _ := relayHandOverLines(relayCancelTermEnded)
			awaitLines(t, rig, whole, sessionID, 1)
			rig.relays.setOwned(endlessTerm())
			later, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			frames := standIn.receive(t, 1)
			requireFrames(t, frames, later)
			requireFrameGap(t, frames[0], false)
		})
	}
}

func TestARegistrationWhoseCreateIsInFlightTellsAtOnceOnlyALossThatNoNoticeTells(t *testing.T) {
	t.Parallel()
	const front = 7
	for _, row := range []struct {
		name                     string
		clamped, confirmed, want bool
	}{
		{"a start after a loss, at a front that the session confirmed before", true, true, true},
		{"a start after a loss, at a new front", true, false, false},
		{"a start with no loss, at a front that the session confirmed before", false, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _, _ := relayRigOverThreeCopies(t)
			const sessionID = "ses_old_end_in_flight"
			registration := confirmingRegistration(t, sessionID, nil)
			rig.subscribe(t, registration)
			streamID := rig.streamID(t)
			if row.confirmed {
				confirmBefore(t, rig, sessionID, session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: front})
			}
			delivery := rig.deps.consumers
			delivery.createsMu.Lock()
			if delivery.creates == nil {
				delivery.creates = map[string]*consumerCreate{}
			}
			delivery.creates[sessionID] = &consumerCreate{start: bus.SessionConsumerStart{Clamped: row.clamped}}
			delivery.createsMu.Unlock()
			t.Cleanup(func() {
				delivery.createsMu.Lock()
				defer delivery.createsMu.Unlock()
				delete(delivery.creates, sessionID)
			})
			var body listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(registration), &body); err != nil {
				t.Fatalf("read the registration: %v", err)
			}
			answer := listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{StreamID: streamID, Gap: new(true)}}
			rig.deps.tellExpiry(testwait.Context(t), rig.deps.clk().Now().Add(time.Minute), body, sessionDeliveryOutcome{streamFirst: front + 1}, &answer, rig.harness.config.logger)
			if answer.Delivery.GapKey != nil || *answer.Delivery.Gap != row.want {
				t.Fatalf("the answer says gap %t under the key %+v; want gap %t and no key", *answer.Delivery.Gap, answer.Delivery.GapKey, row.want)
			}
		})
	}
}

func TestTheGapOfARelaysOwnStartIsKeptUntilAMessageComes(t *testing.T) {
	t.Parallel()
	rig, copies, clk := relayRigOverThreeCopies(t)
	const sessionID = "ses_old_end_gap"
	first := rig.store(t, contracts.LegacyAgentSubject("ses_old_end_bystander"))
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, confirmingRegistration(t, sessionID, nil))
	_, seqs := handOverDirectly(t, rig, sessionID, 3)
	awaitAcked(t, rig.consumers, sessionID, seqs[2])
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: contracts.LegacyAgentSubject(sessionID)}); err != nil {
		t.Fatalf("purge the messages of %s: %v", sessionID, err)
	}

	copies.NameEnd(first, 0)
	rig.relays.setOwned(endlessTerm())
	clk.awaitQuestionArmed(t)
	copies.StoreLaterFrom(first)
	copies.NameEnd(first, testnats.PastServerClocks)
	clk.askAgain(t)
	testwait.Until(t, "the gap of the relay's own start to be on the session's record", func() (*session.KnownExpiry, bool) {
		record, _ := rig.deps.known.Get(sessionID)
		return record.Expiry, record.Expiry != nil && len(record.Expiry.Reports) == 1
	})
	copies.NameTrueEnd()
	rig.relays.clearOwned(nil)
	whole, _ := relayHandOverLines(relayCancelTermEnded)
	awaitLines(t, rig, whole, sessionID, 1)
	rig.relays.setOwned(endlessTerm())

	for range 100 {
		rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		header := standIn.receive(t, 1)[0].msg.Header
		if header.Get(bus.RelayHeaderGap) != "true" {
			continue
		}
		if stream, seq := header.Get(bus.RelayHeaderGapStreamID), header.Get(bus.RelayHeaderGapStreamSeq); stream != session.FrontKeyStream(rig.streamID(t)) || seq != strconv.FormatUint(max(first, 2)-1, 10) {
			t.Fatalf("the gap's key is %s %s; want the stream's front before %d", stream, seq, first)
		}
		return
	}
	t.Fatal("none of 100 frames of the relay's next run carries the gap")
}

func TestARegistrationThatFindsItsConsumerTellsAGapOnlyOnceTheStreamIsKnownToHaveLostMessages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(copies *testnats.ThreeCopies, end uint64)
		gap    bool
	}{
		{"the true end is named", func(copies *testnats.ThreeCopies, _ uint64) { copies.NameTrueEnd() }, false},
		{"the stream stored a later message before the position", func(copies *testnats.ThreeCopies, end uint64) { copies.StoreLaterFrom(end) }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, copies, _ := relayRigOverThreeCopies(t)
			const sessionID = "ses_old_end_standing"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			_, seqs := handOverDirectly(t, rig, sessionID, 3)
			awaitAcked(t, rig.consumers, sessionID, seqs[2])
			made, err := rig.consumers.Info(testwait.Context(t), sessionID)
			if err != nil {
				t.Fatalf("read the consumer of %s: %v", sessionID, err)
			}
			registration := consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), seqs[2])
			for _, answered := range []time.Duration{0, testnats.PastServerClocks} {
				copies.NameEnd(seqs[0], answered)
				requireAnswerGap(t, rig.subscribe(t, registration), false)
			}
			row.answer(copies, seqs[0])
			requireAnswerGap(t, rig.subscribe(t, registration), row.gap)
			if info, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil || !info.Created.Equal(made.Created) {
				t.Fatalf("the consumer after the registrations is %+v, %v; want the one created at %s", info, err, made.Created)
			}
		})
	}
}

func TestASignOffWhileNATSNamesAnOldEndLeavesTheConsumerToTheNextSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lost bool
	}{{"the stream lost nothing", false}, {"the stream grew past the position after a loss", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, copies, _ := relayRigOverThreeCopies(t)
			const sessionID = "ses_old_end_signed_off"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			_, seqs := handOverDirectly(t, rig, sessionID, 3)
			awaitAcked(t, rig.consumers, sessionID, seqs[2])

			copies.NameEnd(seqs[0], 0)
			rig.deregister(t, sessionID, "")
			rig.requireConsumer(t, sessionID)
			want := seqs[2] + 1
			if row.lost {
				stream, err := rig.harness.client.JS().StreamInfo(bus.Stream)
				if err != nil {
					t.Fatalf("read the stream: %v", err)
				}
				want = stream.State.FirstSeq
				copies.StoreLaterFrom(seqs[1])
			}
			copies.NameTrueEnd()
			rig.deps.consumers.retryFailedDeletes(testwait.Context(t), rig.deps, nil)
			rig.requireNoConsumer(t, sessionID)

			if answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-2")); answer.Delivery.ConsumerStart != want {
				t.Fatalf("the registration after the sign-off answered %s; want a consumer at %d", answer.raw, want)
			}
		})
	}
}
