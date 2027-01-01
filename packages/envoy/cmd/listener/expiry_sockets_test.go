//go:build testhooks

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func edgeExpiryRig(t *testing.T, projects ...string) *expiryRig {
	t.Helper()
	grant, err := newEdgeGrant("edge-a", projects, metrics.New())
	if err != nil {
		t.Fatalf("the listener's edge grant: %v", err)
	}
	url := expiryURL(t)
	client := relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld))
	rig := expiryRigOn(t, newRelayRigUnownedOnAs(t, client, url, relayPauseFirst, relayPauseMax, grant))
	rig.join(t, expirySession)
	return rig
}

func (r *expiryRig) openSocket(t *testing.T, url, project string) (*relaySocketRig, *relaySocketClient) {
	t.Helper()
	replica := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
	token := "access-token-of-" + r.sessionID + "-in-" + project
	replica.broker.Says(token, relaySocketAnswer(r.sessionID, replica.caller.JKT(), time.Hour, project))
	client := replica.openWith(t, r.sessionID, token)
	client.subscribeOwn(r.sessionID)
	return replica, client
}

func (c *relaySocketClient) says(word string, frame relayFrameRead) {
	c.t.Helper()
	c.pub(frame.Reply, word)
	c.ping()
	testwait.Receive(c.t, "the socket to pass the host's "+word+" on", c.pongs)
}

func (r *expiryRig) awaitWordsHeard(t *testing.T, host *relaySocketClient) uint64 {
	t.Helper()
	after, streamID := r.store(t, r.inbox()), r.streamID(t)
	host.says(bus.RelayReplyDone, nextMsgFrame(t, host))
	testwait.Eventually(t, "the listener to hear the answer that came after the words", func() bool {
		return r.relays.answeredExpiry(r.sessionID, streamID)(session.ExpiryCandidate{Sequence: after})
	})
	r.awaitWorkAfterReplies(t)
	return after
}

func (r *expiryRig) requireHandedOutAgain(t *testing.T, sequence uint64) {
	t.Helper()
	info := testwait.Until(t, "the consumer to hand the message out again, or to wait for no answer", func() (*jetstream.ConsumerInfo, bool) {
		info := r.sessionConsumer(t, r.sessionID)
		return info, info.NumRedelivered > 0 || info.NumAckPending == 0
	})
	if info.NumRedelivered == 0 {
		t.Fatalf("after the host's nak the consumer waits for %d answers and has everything through %d acknowledged, want the message at %d handed out again",
			info.NumAckPending, info.AckFloor.Stream, sequence)
	}
}

func (r *expiryRig) watchConsumerAnswers(t *testing.T) (next func() string) {
	t.Helper()
	watcher := testnats.Connect(t, r.url)
	answers, err := watcher.SubscribeSync("$JS.ACK." + bus.Stream + "." + fixedConsumerName(t, r.sessionID) + ".>")
	if err != nil {
		t.Fatalf("watch the relay's answers to the consumer: %v", err)
	}
	if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("start watching the relay's answers to the consumer: %v", err)
	}
	return func() string {
		t.Helper()
		answer, err := answers.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the relay's next answer to the consumer: %v", err)
		}
		delivery := *answer
		delivery.Reply = answer.Subject
		meta, err := delivery.Metadata()
		if err != nil {
			t.Fatalf("read the delivery that the answer %q names: %v", answer.Subject, err)
		}
		kind, _, _ := strings.Cut(string(answer.Data), " ")
		return consumerAnswer(kind, meta.Sequence.Stream, meta.NumDelivered)
	}
}

func consumerAnswer(kind string, sequence, delivery uint64) string {
	return fmt.Sprintf("%s to message %d, delivery %d", kind, sequence, delivery)
}

func (r *expiryRig) requireOnlyTheHostsAnswerCounts(t *testing.T, met *metrics.Registry, host *relaySocketClient, frame relayFrameRead, mail uint64, withheld natsgo.Header) {
	t.Helper()
	next := r.watchConsumerAnswers(t)
	conn := r.harness.client.Conn
	if err := conn.PublishMsg(&natsgo.Msg{Subject: frame.Reply, Header: withheld, Data: []byte(bus.RelayReplyNak)}); err != nil {
		t.Fatalf("answer the frame nak, withheld: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the withheld nak: %v", err)
	}
	host.says(bus.RelayReplyDone, frame)
	if got, want := next(), consumerAnswer("+ACK", mail, 1); got != want {
		t.Fatalf("the consumer's first answer is %q, want %q: a socket's withheld nak gives back no message that the host has", got, want)
	}
	refused := 0.0
	if withheld.Get(relayHeaderAnswerReason) != "" {
		refused = 1
	}
	requireCounts(t, met, outcomeCounts{
		outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeRedelivered): 0, handoverReceiptsMetric: 1, outcomeSeries(outcomeNak): 0,
		refusalSeries(withheldAnswerUnknown): refused, outcomeSeries(outcomeRefused): refused, outcomeSeries(outcomeDone): 1,
	})
	after := r.awaitWordsHeard(t, host)
	if got, want := next(), consumerAnswer("+ACK", after, 1); got != want {
		t.Fatalf("the consumer's next answer is %q, want %q: the host's done ends the message, and no second copy of it comes", got, want)
	}
}

func TestTheHostsWordOutranksASocketsWithheldAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                           string
		withheldFirst, answered, naked bool
		withheldNak                    natsgo.Header
	}{
		{name: "received, then withheld"},
		{name: "withheld, then received", withheldFirst: true},
		{name: "received, then withheld, then done", answered: true},
		{name: "withheld, then received, then done", withheldFirst: true, answered: true},
		{name: "received, then withheld, then nak", naked: true},
		{name: "received, then a withheld nak, then done", withheldNak: withheldHeader(withheldAnswerUnknown)},
		{name: "received, then a nak with the bare mark, then done", withheldNak: markedHeader()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := edgeExpiryRig(t, "INFRA", relaySocketProject)
			met := countOutcomes(rig.relayRig)
			proxy := testnats.StartProxy(t, rig.url)
			held := proxy.Withhold("", relayHeaderWithheld)
			t.Cleanup(held.Release)
			_, permitted := rig.openSocket(t, rig.url, relaySocketProject)
			forbidden, _ := rig.openSocket(t, proxy.URL(), "INFRA")
			mail := rig.storeProjectMail(t, relaySocketProject)
			rig.relays.receiptWait = time.Minute
			shortenEdgeNakLadder(rig.relays)
			rig.relays.setOwned(endlessTerm())
			frame := nextMsgFrame(t, permitted)
			testwait.Receive(t, "the withheld answer of the socket that PRIV is forbidden to", held.Held())
			rig.awaitStartJudged(t)

			withheld := func() {
				held.Release()
				if err := forbidden.client.Connection().FlushTimeout(listenerWaitBound(t)); err != nil {
					t.Fatalf("flush the withheld answer: %v", err)
				}
			}
			if row.withheldFirst {
				withheld()
			}
			permitted.says(bus.RelayReplyReceived, frame)
			if row.withheldNak != nil {
				rig.requireOnlyTheHostsAnswerCounts(t, met, permitted, frame, mail, row.withheldNak)
				return
			}
			if !row.withheldFirst {
				withheld()
			}
			if row.naked {
				repeat := proxy.Withhold("", relayHeaderWithheld)
				t.Cleanup(repeat.Release)
				permitted.says(bus.RelayReplyNak, frame)
				rig.requireHandedOutAgain(t, mail)
				again := nextMsgFrame(t, permitted)
				counts := outcomeCounts{
					outcomeSeries(outcomeSent): 2, outcomeSeries(outcomeRedelivered): 0, handoverReceiptsMetric: 1, outcomeSeries(outcomeNak): 1,
					refusalSeries(withheldProjectNotHeld): 1, outcomeSeries(outcomeRefused): 1, outcomeSeries(outcomeDone): 0,
				}
				awaitCounts(t, met, counts)
				permitted.says(bus.RelayReplyDone, again)
				awaitAcked(t, rig.consumers, rig.sessionID, mail)
				counts[outcomeSeries(outcomeDone)] = 1
				requireCounts(t, met, counts)
				return
			}
			if row.answered {
				permitted.says(bus.RelayReplyDone, frame)
			}
			after := rig.awaitWordsHeard(t, permitted)
			done := 1.0
			if row.answered {
				done++
			}
			requireCounts(t, met, outcomeCounts{
				refusalSeries(withheldProjectNotHeld): 1, outcomeSeries(outcomeRefused): 1,
				handoverReceiptsMetric: 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): done,
			})
			if row.withheldFirst || row.answered {
				awaitAcked(t, rig.consumers, rig.sessionID, after)
			}
			rig.endRelay(t)

			next := rig.nextListener(t)
			next.pass(t, walkedAge)
			next.ageOut(t, mail)
			if row.answered {
				next.requireNoLoss(t, "after the host answered the message that one socket withheld", expiryReturn{})
				return
			}
			told := next.requireLoss(t, "after the host received the message that one socket withheld, and never answered it", expiryReturn{}, mail)
			next.nextListener(t).requireNoLoss(t, "once the host has confirmed that notice", expiryReturn{}.confirming(told))
		})
	}
}

func TestAMessageTheHostHasAfterAnUnsavedWithholdingComesAgain(t *testing.T) {
	t.Parallel()
	settings := answerSettings{repeatWait: answerRepeatWait}
	rig := answerRigOn(t, edgeExpiryRelay(t), settings, expiryRigOn)
	rig.join(t, expirySession)
	met := countOutcomes(rig.relayRig)
	rig.told(t, settings)
	rig.deps.consumers.outcomes.follow(rig.relays)
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.withhold(frame)
	rig.awaitHeld(t, frame.seq)
	rig.standIn.reply(frame, bus.RelayReplyReceived)
	again := rig.standIn.collect(t, 1, answerSoon)
	requireSequences(t, again, frame.seq)
	for _, answered := range []relayedFrame{again[0], frame} {
		rig.takeWord(t, doneWord(answered))
		requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeRefused): 1, outcomeSeries(outcomeDone): 1, openReceiptsMetric: 0})
	}
}
