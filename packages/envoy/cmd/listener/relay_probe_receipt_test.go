package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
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

func TestAnOversizeProbeLetsAnAlreadyRecordedReplySettleItOnce(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_oversize_probe_answer"
	rig, fake := newRelayRigOnFakeClock(t)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	subject := contracts.LegacyAgentSubject(sessionID)
	item, seq := rig.storeEvent(t, subject)
	original := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)

	var answers probeTerminalAnswers
	var probe *relayFrame
	withHeldRelayFrame(t, rig, original, func(frame *relayFrame) {
		answers.SessionAcker = frame.acker
		frame.acker = &answers
		frame.answered = true
		frame.probeReply = bus.RelayReplyDone
		probe = frame
	})
	rig.relays.retireOversizeFrame(probe, bus.SessionMessage{Subject: subject, StreamSeq: seq, SessionAcker: &answers}, true)
	if acks := answers.acks.Load(); acks != 0 {
		t.Fatalf("retiring the oversized probe sent %d acknowledgments before processing its saved reply", acks)
	}
	fake.Set(backoff)
	awaitAcked(t, rig.consumers, sessionID, seq)
	if acks, naks := answers.acks.Load(), answers.naks.Load(); acks != 1 || naks != 0 {
		t.Fatalf("the probe got %d acknowledgments and %d negative acknowledgments, want one acknowledgment", acks, naks)
	}
}

// A retained role probe must receive one terminal consumer answer, and its acknowledgement
// must send any receipt owed by a completion that arrived through a forgotten token.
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
			var edge *edgeGrant
			if row.name == withheld {
				edge = testEdgeGrant(t, metrics.New())
			}
			rig, fake := newRelayRigUnownedOnFakeClockAs(t, edge, answeredPublishes(t))
			var publishes atomic.Int32
			rig.relays.cfg.publishDeadLetter = countingPublish(&publishes, 0)(rig.relays.cfg.publishDeadLetter)
			rig.relays.setOwned(endlessTerm())
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
			seq := storeOwed(t, rig, holder, item, header)
			original := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{original}, item)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
			backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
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
			testwait.Until(t, "the relay's receipts to end", func() (int, bool) {
				pending := rig.relays.lines.pending()
				return pending, pending == 0
			})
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

// A taken-over probe must be forgotten with cause pause, and its late done must count once
// without adding a second terminal consumer answer.
func TestATakenOverProbeIsForgottenAndItsLateDoneCountsOnce(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_forgotten", "probe-forgotten", "legion-outbox:31"
	base := newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, answeredPublishes(t))
	holdRouteBounds(base.deps)
	rig := outcomeRigOver(base)
	_, lines := withRelayLog(t, rig)
	rig.relays.setOwned(endlessTerm())
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig.relayRig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	backoff := expireReceiptWaitIntoPause(t, rig.fake, relayPauseFirst)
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

// A probe takeover's acknowledgement must settle the message so removal counts nothing and
// the next floor drops it.
func TestAProbeTakeoversAcknowledgementSettlesTheMessage(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_taken_ack", "probe-taken-ack", "legion-outbox:32"
	base := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	holdRouteBounds(base.deps)
	rig := outcomeRigOver(base)
	rig.relays.setOwned(endlessTerm())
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

// A probe whose run ends before its receipt publishes must leave that receipt owed for the
// next copy's done.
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

// A receipt publish that fails during a restart must leave the message held so the next
// copy's done sends its receipt.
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
	makes(m, r.run, r.start(true))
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

type stoppingAtRead struct {
	context.Context
	reads int
	stop  func()
}

func (c *stoppingAtRead) Err() error {
	if c.reads--; c.reads == 0 {
		c.stop()
	}
	return c.Context.Err()
}

// A probe's settlement has the time of the listener's stop from whichever moment the stop comes: at
// any read of its run's context, or after them. It ends with the stop, and with its run where another
// cause ends that. Control: a cause read before the end takes a stop between the two for another end.
func TestAProbesSettlementHasTheStopsTimeWheneverTheStopComes(t *testing.T) {
	t.Parallel()
	for _, cause := range []relayCancelReason{relayCancelListenerStopping, relayCancelNotOurs} {
		for reads := range 4 {
			t.Run(fmt.Sprintf("%s at read %d", cause, reads), func(t *testing.T) {
				t.Parallel()
				stopCtx, endStop := context.WithCancel(context.Background())
				defer endStop()
				m := &sessionRelays{stopCtx: stopCtx}
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				if reads == 0 {
					cancel(cause)
				}
				settling, end := m.throughStop(&stoppingAtRead{Context: ctx, reads: reads, stop: func() { cancel(cause) }})
				defer end()
				cancel(cause)
				if cause == relayCancelListenerStopping {
					if settling.Err() != nil {
						t.Fatalf("the settlement ended with its run: %v", context.Cause(settling))
					}
					endStop()
				}
				testwait.Receive(t, "the settlement's context to end", settling.Done())
			})
		}
	}
}

func (r *orderRelay) probed(copies int) {
	for i := range copies {
		r.framed(i, 1)
		r.flight.attempt.result <- nil
		<-r.flight.done
	}
}

func (r *orderRelay) finishes(frame int) {
	for _, reply := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
		r.answer(orderEvent{kind: orderAnswered, answer: orderAnswer{token: orderToken{frame: frame}, reply: reply}})
	}
}

// ends ends the relay's run for cause, as the relays' loop does. held is what the run does between
// its cancellation and its return.
func (r *orderRelay) ends(cause relayCancelReason, held func(ended context.Context)) {
	ended, cancel := context.WithCancelCause(context.Background())
	r.relays.stopCtx = context.Background()
	cancel(cause)
	if held != nil {
		held(ended)
	}
	r.relays.relayReturned(ended, r.run)
	r.relays.runExited(r.run, cause)
}

func (r *orderRelay) pauses(t *testing.T) {
	t.Helper()
	if _, sent, waits := r.relays.receiptDeadline(r.run); !waits || !r.relays.rememberProbe(r.run, sent) {
		t.Fatal("the plant did not take: the relay did not pause on its frame")
	}
}

// handsOver has the run hand its messages over, and does what comes while its pull detaches.
func (r *orderRelay) handsOver(detaching func()) func(ended context.Context) {
	return func(ended context.Context) {
		r.relays.handOver(r.run, answeringPull{answers: detaching}, r.run.endCause(ended))
	}
}

func (r *orderRelay) requireSettled(t *testing.T, receipts, acks, naks int32) {
	t.Helper()
	if !r.relays.lines.wait(testwait.Context(t)) {
		t.Fatal("the stop's work did not end")
	}
	if r.receipts.Load() != receipts || r.acks.Load() != acks || r.naks.Load() != naks {
		t.Errorf("the relay stored %d role receipts, acknowledged %d times and gave back %d times, want %d, %d and %d",
			r.receipts.Load(), r.acks.Load(), r.naks.Load(), receipts, acks, naks)
	}
}

type answeringPull struct {
	orderPull
	answers func()
}

func (p answeringPull) Detach(context.Context) error { p.answers(); return nil }

// A stop can overtake a run between its pause and its probe, so the run hands over its messages. An
// answer that comes meanwhile is settled, and a message with no answer goes back to the server.
// Control: a hand-over that forgets the answered probe leaves it with neither.
func TestAStopSettlesAProbeAnsweredDuringItsRunsHandOver(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("answered: %t", answered), func(t *testing.T) {
			t.Parallel()
			r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}}})
			defer close(r.abandoned)
			r.probed(1)
			r.pauses(t)
			r.ends(relayCancelListenerStopping, r.handsOver(func() {
				if answered {
					r.finishes(0)
				}
			}))
			if answered {
				r.requireSettled(t, 1, 1, 0)
			} else {
				r.requireSettled(t, 0, 0, 1)
			}
		})
	}
}

// Only the listener's stop settles the probe of a run that ends. A run that ends for another cause
// leaves the message to the session's next relay, and keeps nothing of it, whenever its answer came:
// a returned run can stand for its session long after. Control: a run that keeps every answered probe
// keeps the ended relay's record and the message with it.
func TestARunThatEndsWithoutTheListenersStopKeepsNoAnsweredProbe(t *testing.T) {
	t.Parallel()
	for _, cause := range []relayCancelReason{relayCancelNotOurs, relayCancelNewEpoch} {
		for _, handsOver := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, answered during its hand-over: %t", cause, handsOver), func(t *testing.T) {
				t.Parallel()
				r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}}})
				defer close(r.abandoned)
				r.probed(1)
				r.pauses(t)
				if handsOver {
					r.ends(cause, r.handsOver(func() { r.finishes(0) }))
				} else {
					r.finishes(0)
					r.ends(cause, nil)
				}
				if r.run.probe != nil {
					t.Error("the returned run still holds the probe that its session answered")
				}
				r.requireSettled(t, 0, 0, 0)
			})
		}
	}
}

// A read found the message's stream replaced while its probe was out, so no later relay gets the
// message: a stop that ends the relay before the probe settles sends the receipt it owes and
// acknowledges nothing. Control: a run that claims the receipt as it leaves keeps the relay's end
// from sending it.
func TestAStopSendsTheReceiptOfAProbeWhoseStreamIsGone(t *testing.T) {
	t.Parallel()
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}})
	defer close(r.abandoned)
	m := r.relays
	m.probeIncarnationRead = func(context.Context, *relayRun, *relayFrame) (*jetstream.ConsumerInfo, *bus.ExactReading, probeIncarnation) {
		return nil, nil, probeMismatch
	}
	r.probed(2)
	m.presenceSweep("another-stream", 1, m.presenceReadStarts())
	if !r.run.relay.streamRetired {
		t.Fatal("the plant did not take: the sweep left the message's stream in place")
	}
	r.finishes(0)
	unlock := m.delivery.locks.lock(orderSessionID)
	r.ends(relayCancelListenerStopping, nil)
	unlock()
	r.requireSettled(t, 1, 0, 0)
}

// An earlier copy's receipt can be on its way while a probe's done comes. Where it fails after the
// stop has ended the relay, also while the probe's answer is still being recorded, the receipt is owed
// again, and the probe's settlement sends it before its acknowledgement. Control: a settlement that
// finds no claim in the ended record, or asks for one only before it waits, acknowledges first.
func TestAStopSendsAProbesReceiptAgainWhereAnEarlierCopysFailed(t *testing.T) {
	t.Parallel()
	for _, recording := range []bool{false, true} {
		t.Run(fmt.Sprintf("the probe's answer is being recorded: %t", recording), func(t *testing.T) {
			t.Parallel()
			r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}, {frame: 1}}})
			defer close(r.abandoned)
			m := r.relays
			failing := make(chan struct{})
			var calls atomic.Int32
			m.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
				if calls.Add(1) == 1 {
					<-failing
					return errOrderReceiptUnstored
				}
				if acks := r.acks.Load(); acks != 0 {
					t.Errorf("the relay acknowledged the message %d times before its receipt was stored", acks)
				}
				r.receipts.Add(1)
				return nil
			}
			r.probed(1)
			r.finishes(0)
			m.forget(r.run, relayForgetOther)
			r.created = r.created.Add(time.Minute)
			r.run.consumerCreated = r.created
			makes(m, r.run, r.start(true))
			for copy := 1; copy <= 2; copy++ {
				r.framed(copy, 1)
				r.flight.attempt.result <- nil
				<-r.flight.done
			}
			r.finishes(1)
			probe, write := r.frames[1], &answerWrite{ended: make(chan struct{})}
			held := &heldRelayAnswer{}
			if recording {
				m.framesMu.Lock()
				probe.write, probe.recordedFirst = write, true
				m.heldAnswers = map[string]map[session.ExpiryKey]*heldRelayAnswer{orderSessionID: {probe.expiryKey(): held}}
				m.framesMu.Unlock()
			}
			unlock := m.delivery.locks.lock(orderSessionID)
			r.ends(relayCancelListenerStopping, nil)
			if recording {
				testwait.Eventually(t, "the settlement to wait for the write of the probe's answer", func() bool {
					m.framesMu.Lock()
					defer m.framesMu.Unlock()
					return held.frame == probe
				})
			}
			close(failing)
			testwait.Eventually(t, "the earlier copy's receipt to be owed again", func() bool {
				m.framesMu.Lock()
				defer m.framesMu.Unlock()
				return probe.identity.role == relayRoleOwed
			})
			close(write.ended)
			unlock()
			r.requireSettled(t, 1, 1, 1)
		})
	}
}

// A probe's receipt that is on its way when the stop comes goes on past its run, and ends with the
// stop's time: the message is given back and not acknowledged. Control: a settlement that no stop's
// end reaches keeps the stop waiting.
func TestAProbesReceiptEndsWithTheStopsTime(t *testing.T) {
	t.Parallel()
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}})
	defer close(r.abandoned)
	m := r.relays
	sending := make(chan context.Context, 1)
	m.cfg.publishDeadLetter = func(ctx context.Context, _ string, _ contracts.Envelope, _ string) error {
		sending <- ctx
		<-ctx.Done()
		return ctx.Err()
	}
	r.probed(2)
	r.finishes(0)
	stopCtx, endStop := context.WithCancel(context.Background())
	defer endStop()
	m.stopCtx = stopCtx
	running, cancel := context.WithCancelCause(context.Background())
	left := make(chan struct{})
	go func() {
		defer close(left)
		m.settleProbeBeforeRewind(running, r.run)
	}()
	publish := testwait.Receive(t, "the receipt's publish to begin", sending)
	cancel(relayCancelListenerStopping)
	testwait.Receive(t, "the run to leave", left)
	m.runExited(r.run, relayCancelListenerStopping)
	if publish.Err() != nil {
		t.Error("the receipt's publish ended with its run, before the stop's time")
	}
	endStop()
	r.requireSettled(t, 0, 0, 1)
}

// A nak through a token forgotten while its receipt is owed again must still count.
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

func TestAPausedRelayStartsAgainWhereTheServerCannotReadItsMessage(t *testing.T) {
	t.Parallel()
	const sessionID, payload = "ses_probe_damaged", "probe-damaged-message"
	ctx := testwait.Context(t)
	server, url := testnats.Start(t)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	subject := contracts.LegacyAgentSubject(sessionID)
	client := rig.harness.client
	ack, err := client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, payload)))
	if err != nil {
		t.Fatalf("store the frame's message: %v", err)
	}
	stored, err := client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the frame's message: %v", err)
	}
	awaitSessionConsumerStored(t, client.Conn, sessionID)
	consumer, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	run := &relayRun{sessionID: sessionID, consumerName: consumer.Name, consumerCreated: consumer.Created}
	frame := &relayFrame{streamID: rig.streamID(t), streamSeq: ack.Sequence, subject: subject, storedAt: stored.Time}
	judged := func() probeIncarnation {
		_, _, incarnation := rig.relays.probeIncarnationMatches(ctx, run, frame)
		return incarnation
	}
	if got := judged(); got != probeMatches {
		t.Fatalf("UNKNOWN: before the damage the probe judges the frame's delivery %d, want %d", got, probeMatches)
	}
	restart := func() {
		t.Helper()
		reconnects := client.Conn.Stats().Reconnects
		server.FlipStored(t, bus.Stream, []byte(payload))
		testwait.Eventually(t, "the listener to reconnect", func() bool {
			return client.Conn.Stats().Reconnects > reconnects && client.Conn.IsConnected()
		})
	}
	restart()
	if got := judged(); got != probeMismatch {
		t.Errorf("the probe judges the delivery of a message that the server cannot read %d, want %d: the relay would stay paused on it", got, probeMismatch)
	}
	restart()
	if got := judged(); got != probeMatches {
		t.Errorf("with the message whole again the probe judges its delivery %d, want %d", got, probeMatches)
	}
}

func TestARetainedProbeAnsweredDoneLeavesItsFrameWhenTheReceiptFailsPastTheHandOver(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_left", "probe-left", "legion-outbox:32"
	rig, fake := newRelayRigUnownedOnFakeClock(t, answeredPublishes(t))
	var publishes atomic.Int32
	rig.relays.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		publishes.Add(1)
		return natsgo.ErrTimeout
	}
	var left atomic.Int64
	left.Store(int64(time.Minute))
	rig.relays.setOwned(&relayTerm{ctx: t.Context(), handedOver: func() time.Duration { return time.Duration(left.Load()) }})
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	requireFrames(t, session.receive(t, 1), item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	ctx := testwait.Context(t)
	consumer, err := rig.consumers.Info(ctx, holder)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", holder, err)
	}
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the probe's message at %d: %v", seq, err)
	}
	run := &relayRun{sessionID: holder, consumerName: consumer.Name, consumerCreated: consumer.Created}
	answers := &countingAcker{}
	owed := &relayRoleReceipt{owed: bus.KeepOf(contracts.LegacyAgentSubject(holder), header).Receipt, item: roleReceiptItem(item), storedAt: stored.Time, delivered: 1}
	run.probe = &relayFrame{run: run, acker: answers, receipt: owed, wholeDone: true, delivered: 1,
		streamID: rig.streamID(t), streamSeq: seq, subject: stored.Subject, storedAt: stored.Time, probeReply: bus.RelayReplyDone}
	fake.StepWall(time.Second)
	left.Store(0)
	var goesOn bool
	var why relayCancelReason
	testwait.Returns(t, "the settle of the probe to return with no wait", func() { goesOn, why = rig.relays.settleProbeBeforeRewind(ctx, run) })
	if n := publishes.Load(); n != 1 || !goesOn || why != relayCancelUnknown {
		t.Fatalf("UNKNOWN: the settle attempted %d receipt publishes and returned %t, %v; want 1 attempt and true, %v", n, goesOn, why, relayCancelUnknown)
	}
	if acks, naks := answers.acks.Load(), answers.naks.Load(); acks != 0 || naks != 0 {
		t.Fatalf("the probe's frame got %d acknowledgements and %d refusals, want none: its receipt failed past the hand-over, so the frame is the next relay's", acks, naks)
	}
}

// NATS stores a message whose header nobody can decode, and nats.go delivers it without a header.
func TestASessionPausedOnAMessageWithABrokenHeaderAnswersItsProbe(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probe_broken_header"
	rig, fake := newRelayRigOnFakeClock(t)
	session := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	subject := contracts.LegacyAgentSubject(sessionID)
	item := listenerTestEnvelope(subject, "probe-broken-header")
	testnats.PublishHeaderBlock(t, rig.url, "", subject, []byte("NATS/1.0\r\nName value\r\n\r\n"), marshalListenerEnvelope(t, item))
	first := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{first}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	fake.Set(expireReceiptWaitIntoPause(t, fake, relayPauseFirst))
	probe := session.receive(t, 1)[0]
	want := maps.Clone(first.msg.Header)
	want.Set(relayHeaderSending, "2")
	if probe.msg.Reply != first.msg.Reply || string(probe.msg.Data) != string(first.msg.Data) || !maps.EqualFunc(probe.msg.Header, want, slices.Equal) {
		t.Fatalf("the probe is %+v on %s with %s, want the first frame again: %+v on %s with %s",
			probe.msg.Header, probe.msg.Reply, probe.msg.Data, want, first.msg.Reply, first.msg.Data)
	}
	session.reply(probe, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, first.seq)
	rig.noneThroughMarker(t, session, sessionID)
	requireRewinds(t, rig, sessionID, "reply")
}
