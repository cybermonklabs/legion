package main

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
		{reserved, 1, 0},
		{withheld, 0, 0},
		{failed, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const holder, role, key = "ses_probe_terminal", "probe-terminal", "legion-outbox:30"
			rig, fake := newRelayRigUnownedOnFakeClock(t, answeredPublishes(t))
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
	base := newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, answeredPublishes(t))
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
