package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type probeTerminalAnswers struct {
	bus.SessionAcker
	acks, naks atomic.Int32
}

func (a *probeTerminalAnswers) Ack() error {
	a.acks.Add(1)
	return a.SessionAcker.Ack()
}

func (a *probeTerminalAnswers) NakWithDelay(delay time.Duration) error {
	a.naks.Add(1)
	return a.SessionAcker.NakWithDelay(delay)
}

// A paused relay's probe of a role message gets one terminal answer on the consumer, and the role
// receipt is sent once its message completed. A takeover that reserved the probe copies it to the
// kept lane and acknowledges it; the session's done through the probe's forgotten token completed
// the message first, so that acknowledgement sends the receipt the completion owes, with no answer
// of its own (E9). A withheld done to the retained probe acknowledges it and sends none, and a done
// during a failed claim read completes it and sends the receipt with the acknowledgement. Control:
// an acknowledgement outside the frame's answer that runs no receipt check sends no receipt.
func TestARetainedRoleProbeHasOneTerminalAnswer(t *testing.T) {
	t.Parallel()
	const (
		reserved = "done after takeover reserved the probe"
		withheld = "withheld done on a retained probe"
		failed   = "done during a failed claim read"
	)
	for _, row := range []struct {
		name     string
		copies   int
		receipts int32
	}{
		{reserved, 1, 1},
		{withheld, 0, 0},
		{failed, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const holder, role, key = "ses_probe_terminal", "probe-terminal", "legion-outbox:30"
			rig, fake := newRelayRigUnownedOnFakeClock(t)
			var publishes atomic.Int32
			rig.relays.cfg.publishDeadLetter = countingPublish(&publishes, 0)(rig.relays.cfg.publishDeadLetter)
			rig.relays.setOwned(true)
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
			seq := storeOwed(t, rig, holder, item, header)
			original := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{original}, item)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
			expireReceiptWait(t, fake)
			backoff := fake.Now().Add(relayPauseFirst)
			fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
			var answers probeTerminalAnswers
			withHeldRelayFrame(t, rig, original, func(frame *relayFrame) {
				answers.SessionAcker = frame.acker
				frame.acker = &answers
			})

			if row.name == withheld {
				fake.Set(backoff)
				probe := session.receive(t, 1)[0]
				if probe.seq != seq || probe.msg.Reply != original.msg.Reply {
					t.Fatalf("want the retained probe of %d on %s, got %d on %s", seq, original.msg.Reply, probe.seq, probe.msg.Reply)
				}
				done := natsgo.NewMsg(probe.msg.Reply)
				done.Data = []byte(bus.RelayReplyDone)
				done.Header.Set(relayHeaderWithheld, "true")
				if err := session.conn.PublishMsg(done); err != nil {
					t.Fatal(err)
				}
			} else {
				entered, resume := make(chan struct{}), make(chan struct{})
				block := sync.OnceFunc(func() {
					close(entered)
					<-resume
				})
				release := sync.OnceFunc(func() { close(resume) })
				t.Cleanup(release)
				var faults takeoverFaultSet
				if row.name == reserved {
					if _, _, err := rig.harness.registry.SetRole("ses_probe_next", rig.harness.config.machineID, role, false); err != nil {
						t.Fatal(err)
					}
					faults.relayCopy = func(string, uint64) error {
						block()
						return nil
					}
				} else {
					faults.relayClaimRead = func(string) error {
						block()
						return errDelivererRefused
					}
				}
				setTakeoverFaults(t, rig.harness.config, faults)
				fake.Set(backoff)
				testwait.Receive(t, row.name, entered)
				const other = "ses_probe_barrier"
				barrier := startSessionStandInOn(t, session.conn, other, nil)
				rig.subscribe(t, consumerRegistration(other, "epoch-1"))
				marker := rig.noneThroughMarker(t, barrier, other)
				session.reply(original, bus.RelayReplyDone)
				barrier.reply(marker, bus.RelayReplyDone)
				awaitAcked(t, rig.consumers, other, marker.seq)
				release()
			}

			testwait.Until(t, "the original delivery's terminal answer", func() (int32, bool) {
				if answers.naks.Load() != 0 {
					t.Fatal("the relay gave the retained frame back instead of acknowledging it")
				}
				n := answers.acks.Load()
				return n, n != 0
			})
			awaitAcked(t, rig.consumers, holder, seq)
			marker := rig.noneThroughMarker(t, session, holder)
			session.reply(marker, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, marker.seq)
			if acks, naks := answers.acks.Load(), answers.naks.Load(); acks != 1 || naks != 0 {
				t.Fatalf("sequence %d got %d acknowledgements and %d refusals, want one acknowledgement only", seq, acks, naks)
			}
			if copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID); copies != row.copies {
				t.Fatalf("the kept lane has %d copies of %s, want %d", copies, item.EventID, row.copies)
			}
			if n := publishes.Load(); n != row.receipts {
				t.Fatalf("the relay attempted %d receipt publishes, want %d", n, row.receipts)
			}
			if row.receipts == 1 {
				requireReceipt(t, rig, item, id, key, holder, role)
			} else if sent := append(sentTo(t, rig.harness.client, receiptDaemon), reportsOn(t, rig.harness.client, receiptReports)...); len(sent) != 0 {
				t.Fatalf("the daemon received %+v, want no receipt", sent)
			}
		})
	}
}

// When a takeover copies a paused relay's probe, a role message, to the role's next holder, the
// relay forgets the probe's reply token as a pause does (reserveProbeTakeover): it writes one
// forget record of cause pause naming the probe's sequence, and a done the session sends on the
// copy it holds counts one done in the relay's record and answers the server nothing, so the
// takeover's acknowledgement is the delivery's one terminal answer.
func TestATakenOverProbeIsForgottenAndItsLateDoneCountsOnce(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_forgotten", "probe-forgotten", "legion-outbox:31"
	base := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	holdRouteBounds(base.deps)
	rig := outcomeRigOver(base)
	_, lines := withRelayLog(t, rig)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig.relayRig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	expireReceiptWait(t, rig.fake)
	backoff := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	var answers probeTerminalAnswers
	withHeldRelayFrame(t, rig.relayRig, original, func(frame *relayFrame) {
		answers.SessionAcker = frame.acker
		frame.acker = &answers
	})

	entered, resume := make(chan struct{}), make(chan struct{})
	block := sync.OnceFunc(func() {
		close(entered)
		<-resume
	})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	if _, _, err := rig.harness.registry.SetRole("ses_probe_forgotten_next", rig.harness.config.machineID, role, false); err != nil {
		t.Fatal(err)
	}
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: func(string, uint64) error {
		block()
		return nil
	}})
	rig.fake.Set(backoff)
	testwait.Receive(t, "the takeover's copy, after it reserved the probe", entered)
	forgets := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": holder}, 1)
	if forgets[0]["cause"] != string(relayForgetPause) || !slices.Equal(recordSeqs(t, forgets[0]), []uint64{seq}) {
		t.Fatalf("the takeover wrote the forget record %v, want cause pause naming %d", forgets[0], seq)
	}
	session.reply(original, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	release()

	awaitAcked(t, rig.consumers, holder, seq)
	marker := rig.noneThroughMarker(t, session, holder)
	session.reply(marker, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, marker.seq)
	if acks, naks := answers.acks.Load(), answers.naks.Load(); acks != 1 || naks != 0 {
		t.Fatalf("sequence %d got %d acknowledgements and %d refusals, want one acknowledgement only", seq, acks, naks)
	}
	if forgets := relayRecordsIn(lines.String(), relayEventForget, map[string]any{"session_id": holder, "cause": string(relayForgetPause)}); len(forgets) != 1 {
		t.Fatalf("the relay wrote %d pause forget records, want the takeover's one: %v", len(forgets), forgets)
	}
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
}

// A role takeover that copies a paused relay's probe, a role message the session never answered, to
// the role's next holder acknowledges the message outside any frame's answer (reserveProbeTakeover,
// then acknowledgedOf), and that acknowledgement settles it, as a takeover in the pass does: once
// the stream removes the message, the removal counts no stream_removed, and the floor that the next
// start reads drops it from the record. Control: a probe takeover whose acknowledgement the record
// does not take leaves the message owed, so its removal counts one stream_removed.
func TestAProbeTakeoversAcknowledgementSettlesTheMessage(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_taken_ack", "probe-taken-ack", "legion-outbox:32"
	base := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	holdRouteBounds(base.deps)
	rig := outcomeRigOver(base)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, false)
	seq := storeOwed(t, rig.relayRig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	expireReceiptWait(t, rig.fake)
	backoff := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	if _, _, err := rig.harness.registry.SetRole(holder+"_next", rig.harness.config.machineID, role, false); err != nil {
		t.Fatal(err)
	}
	rig.fake.Set(backoff)
	awaitAcked(t, rig.consumers, holder, seq)
	relayPassedTo(t, rig.relayRig, session, holder)
	if copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID); copies != 1 {
		t.Fatalf("the kept lane has %d copies of %s, want the takeover's one", copies, item.EventID)
	}
	rig.streamRemoved(t, seq)
	requireCounts(t, rig.met, outcomeCounts{expirySeries(expiryStreamRemoved): 0, openReceiptsMetric: 0})
	view := rig.restartedView(t, session, holder, consumerRegistration(holder, "epoch-2"))
	if slices.Contains(view.kept, seq) || slices.Contains(view.identities, seq) {
		t.Fatalf("after the restart's floor read the record holds messages %v and settled %v, want %d dropped", view.identities, view.kept, seq)
	}
}

// A probe's done owes the role receipt, and the probe never settles: its run's context ends
// first, so settleProbeBeforeRewind returns before the receipt's publish. The message stays held
// with its receipt owed, and its next copy, framed after a RestartAtFloor and answered done, sends
// the one receipt. Control: the receipt marked sent at the done, before its publish, folds the
// next copy and sends none.
func TestAProbesReceiptLostToItsRunsEndIsSentByTheNextCopysDone(t *testing.T) {
	t.Parallel()
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0, notice: true}, {frame: 1}}})
	defer close(r.abandoned)
	whole, later := orderToken{frame: 0}, orderToken{frame: 1}
	for _, e := range []orderEvent{
		{kind: orderFramed, copy: 0, delivered: 1}, {kind: orderPublished, copy: 0},
		{kind: orderFramed, copy: 1}, {kind: orderTooLarge, copy: 1}, {kind: orderPublished, copy: 1},
		{kind: orderAnswered, answer: orderAnswer{token: whole, reply: bus.RelayReplyReceived}},
		{kind: orderAnswered, answer: orderAnswer{token: whole, reply: bus.RelayReplyDone}},
	} {
		r.step(e)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if settled, _ := r.relays.settleProbeBeforeRewind(ended, r.run); settled {
		t.Fatal("the probe settled on an ended run, want it left before its receipt's publish")
	}
	for _, e := range []orderEvent{
		{kind: orderRestartAtFloor, priorDelivered: true},
		{kind: orderFramed, copy: 2, delivered: 1}, {kind: orderPublished, copy: 2},
		{kind: orderAnswered, answer: orderAnswer{token: later, reply: bus.RelayReplyReceived}},
		{kind: orderAnswered, answer: orderAnswer{token: later, reply: bus.RelayReplyDone}},
	} {
		r.step(e)
	}
	if sent := r.receipts.Load(); sent != 1 {
		t.Fatalf("the relay sent %d role receipts, want 1 at the next copy's done", sent)
	}
}

// A done owes the role receipt and its publish fails while a restart frames the message again:
// the record keeps the message with its receipt owed, so the copy framed meanwhile is the
// message's and not folded, and its done sends the one receipt. Control: the receipt marked sent
// at the done, before its publish, folds that copy and sends none.
func TestAReceiptWhosePublishFailsDuringARestartIsSentByTheNextCopysDone(t *testing.T) {
	t.Parallel()
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}}})
	defer close(r.abandoned)
	failing := make(chan struct{})
	var calls atomic.Int32
	r.relays.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		if calls.Add(1) == 1 {
			<-failing
			return errors.New("the receipt's publish failed")
		}
		r.receipts.Add(1)
		return nil
	}
	first, later := orderToken{frame: 0}, orderToken{frame: 1}
	for _, e := range []orderEvent{
		{kind: orderFramed, copy: 0, delivered: 1}, {kind: orderPublished, copy: 0},
		{kind: orderAnswered, answer: orderAnswer{token: first, reply: bus.RelayReplyReceived}},
	} {
		r.step(e)
	}
	r.answer(orderEvent{kind: orderAnswered, answer: orderAnswer{token: first, reply: bus.RelayReplyDone}})
	m := r.relays
	m.forget(r.run, relayForgetOther)
	r.created = r.created.Add(time.Minute)
	r.run.consumerCreated = r.created
	m.relayStarted(r.run, r.start(true, true))
	r.framed(1, 1)
	r.flight.attempt.result <- nil
	if err := <-r.flight.done; err != nil {
		t.Fatalf("publish the copy framed after the restart: %v", err)
	}
	close(failing)
	m.lines.Wait()
	for _, e := range []orderEvent{
		{kind: orderAnswered, answer: orderAnswer{token: later, reply: bus.RelayReplyReceived}},
		{kind: orderAnswered, answer: orderAnswer{token: later, reply: bus.RelayReplyDone}},
	} {
		r.step(e)
	}
	if sent := r.receipts.Load(); sent != 1 {
		t.Fatalf("the relay stored %d role receipts after %d publishes, want 1 at the next copy's done", sent, calls.Load())
	}
}

// A done owes the role receipt and its publish fails for a reason that can pass, so the relay
// naks the frame and the receipt stays owed. The server's next copy is framed, and a restart
// forgets it before the session's nak to it arrives: the relay keeps that copy's token while the
// receipt is unsettled, so the nak through it counts one nak. Control: refusing every token of a
// message whose receipt is due keeps none, and the nak counts nothing.
func TestANakToACopyForgottenWhileItsReceiptIsOwedAgainCounts(t *testing.T) {
	t.Parallel()
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}}})
	defer close(r.abandoned)
	var calls atomic.Int32
	r.relays.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		if calls.Add(1) == 1 {
			return errors.New("the receipt's publish failed")
		}
		r.receipts.Add(1)
		return nil
	}
	first, retry := orderToken{frame: 0}, orderToken{frame: 1}
	for _, e := range []orderEvent{
		{kind: orderFramed, copy: 0, delivered: 1}, {kind: orderPublished, copy: 0},
		{kind: orderAnswered, answer: orderAnswer{token: first, reply: bus.RelayReplyReceived}},
		{kind: orderAnswered, answer: orderAnswer{token: first, reply: bus.RelayReplyDone}},
		{kind: orderFramed, copy: 1, delivered: 2}, {kind: orderPublished, copy: 1},
		{kind: orderRestart, priorDelivered: true},
		{kind: orderAnswered, answer: orderAnswer{token: retry, reply: bus.RelayReplyNak}},
	} {
		r.step(e)
	}
	if got := r.counts(); got.nak != 1 || got.done != 1 {
		t.Fatalf("the relay counted %d naks and %d completions, want the forgotten copy's one nak and the one completion", got.nak, got.done)
	}
}
